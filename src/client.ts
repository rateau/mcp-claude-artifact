import { createHash } from "node:crypto";
import { ArtifactError, redactSecrets } from "./errors.js";
import { stripServedPage } from "./html.js";
import { API_ORIGIN, MAX_TEXT_FILE_BYTES, MAX_TEXT_TOTAL_BYTES, OAUTH_BETA, USER_AGENT } from "./limits.js";
import { parseArtifactRef, type ArtifactRef } from "./ref.js";
import { decodeUtf8, guessContentType, isTextType, quoteRelativePath } from "./text.js";

export interface ArtifactFileInfo {
  path: string;
  size?: number;
  contentType: string;
  sha256?: string;
  text: boolean;
  /** True when the file belongs to the artifact type (the editor shell), not the design. */
  ofType: boolean;
}

export interface ArtifactListing {
  slug: string;
  url: string;
  version: string;
  title?: string;
  files: ArtifactFileInfo[];
}

export interface ArtifactTextFile {
  path: string;
  contentType: string;
  sha256?: string;
  size: number;
  content: string;
}

export interface SkippedFile {
  path: string;
  reason: "binary" | "too_large" | "of_type";
  contentType: string;
  size?: number;
}

export interface ArtifactSources {
  slug: string;
  url: string;
  version: string;
  title?: string;
  files: ArtifactTextFile[];
  skipped: SkippedFile[];
}

export interface ArtifactClientOptions {
  token: string;
  /** Called once after the artifact API rejects the access token. Returns the replacement. */
  refresh?: () => Promise<string>;
  fetchImpl?: typeof fetch;
  /** Test hook. Production always uses https://api.anthropic.com. */
  apiOrigin?: string;
}

interface ManifestEntry {
  path: string;
  size?: number;
  contentType: string;
  sha256?: string;
  ofType: boolean;
}

interface Boot {
  version: string;
  title?: string;
  assetToken?: string;
  allowSource: boolean;
  files: ManifestEntry[];
}

const VERSION_RE = /^[A-Za-z0-9._-]{1,128}$/;

export function listArtifactFiles(artifact: string, options: ArtifactClientOptions): Promise<ArtifactListing> {
  const ref = parseArtifactRef(artifact);
  return new Reader(ref, options).listing();
}

export function readArtifactFile(
  artifact: string,
  path: string,
  options: ArtifactClientOptions,
): Promise<ArtifactTextFile & { slug: string; url: string; version: string }> {
  const ref = parseArtifactRef(artifact);
  return new Reader(ref, options).readFile(path);
}

export function readArtifactSources(
  artifact: string,
  includeTypeFiles: boolean,
  options: ArtifactClientOptions,
): Promise<ArtifactSources> {
  const ref = parseArtifactRef(artifact);
  return new Reader(ref, options).readSources(includeTypeFiles);
}

class Reader {
  private bootPromise: Promise<Boot> | null = null;
  private accessToken: string;
  private authRetried = false;

  constructor(
    private readonly ref: ArtifactRef,
    private readonly options: ArtifactClientOptions,
  ) {
    this.accessToken = options.token;
  }

  async listing(): Promise<ArtifactListing> {
    const boot = await this.boot();
    return this.describe(boot);
  }

  async readFile(path: string): Promise<ArtifactTextFile & { slug: string; url: string; version: string }> {
    const boot = await this.boot();
    const entry = this.entry(boot, path);
    const file = await this.loadText(boot, entry);
    return { slug: this.ref.slug, url: this.ref.canonicalUrl, version: boot.version, ...file };
  }

  async readSources(includeTypeFiles: boolean): Promise<ArtifactSources> {
    const boot = await this.boot();
    const files: ArtifactTextFile[] = [];
    const skipped: SkippedFile[] = [];
    let total = 0;
    for (const entry of boot.files) {
      if (entry.ofType && !includeTypeFiles) {
        skipped.push(skip(entry, "of_type"));
        continue;
      }
      if (!isTextType(entry.contentType)) {
        skipped.push(skip(entry, "binary"));
        continue;
      }
      if (entry.size !== undefined && entry.size > MAX_TEXT_FILE_BYTES) {
        skipped.push(skip(entry, "too_large"));
        continue;
      }
      if (entry.size !== undefined && total + entry.size > MAX_TEXT_TOTAL_BYTES) {
        skipped.push(skip(entry, "too_large"));
        continue;
      }
      let file: ArtifactTextFile;
      try {
        file = await this.loadText(boot, entry);
      } catch (error) {
        if (error instanceof ArtifactError && error.code === "binary") {
          skipped.push(skip(entry, "binary"));
          continue;
        }
        if (error instanceof ArtifactError && error.code === "too_large") {
          skipped.push(skip(entry, "too_large"));
          continue;
        }
        throw error;
      }
      if (total + file.size > MAX_TEXT_TOTAL_BYTES) {
        skipped.push(skip(entry, "too_large"));
        continue;
      }
      total += file.size;
      files.push(file);
    }
    const described = this.describe(boot);
    return { ...described, files, skipped };
  }

  private describe(boot: Boot): ArtifactListing {
    const listing: ArtifactListing = {
      slug: this.ref.slug,
      url: this.ref.canonicalUrl,
      version: boot.version,
      files: boot.files.map((entry) => {
        const info: ArtifactFileInfo = {
          path: entry.path,
          contentType: entry.contentType,
          text: isTextType(entry.contentType),
          ofType: entry.ofType,
        };
        if (entry.size !== undefined) info.size = entry.size;
        if (entry.sha256) info.sha256 = entry.sha256;
        return info;
      }),
    };
    if (boot.title) listing.title = boot.title;
    return listing;
  }

  private entry(boot: Boot, path: string): ManifestEntry {
    const found = boot.files.find((file) => file.path === path);
    if (!found) {
      throw new ArtifactError(
        "protocol",
        `No file "${path}" in version ${boot.version} of this artifact. Call list_artifact_files to see the paths.`,
      );
    }
    return found;
  }

  private async loadText(boot: Boot, entry: ManifestEntry): Promise<ArtifactTextFile> {
    if (!isTextType(entry.contentType)) {
      const size = entry.size === undefined ? "" : `, ${entry.size} bytes`;
      throw new ArtifactError(
        "binary",
        `"${entry.path}" is a binary asset (${entry.contentType}${size}). This server returns text source only and does not write the file to disk.`,
      );
    }
    if (entry.size !== undefined && entry.size > MAX_TEXT_FILE_BYTES) {
      throw new ArtifactError(
        "too_large",
        `"${entry.path}" is ${entry.size} bytes, above the ${MAX_TEXT_FILE_BYTES} byte text limit for a tool response. It was not written to disk.`,
      );
    }
    const bytes = await this.download(boot, entry.path);
    if (bytes.byteLength > MAX_TEXT_FILE_BYTES) {
      throw new ArtifactError(
        "too_large",
        `"${entry.path}" is ${bytes.byteLength} bytes, above the ${MAX_TEXT_FILE_BYTES} byte text limit for a tool response. It was not written to disk.`,
      );
    }
    if (entry.size !== undefined && entry.size !== bytes.byteLength) {
      throw new ArtifactError(
        "protocol",
        `The bytes for "${entry.path}" are ${bytes.byteLength} bytes but the manifest says ${entry.size}. Nothing was saved.`,
      );
    }
    const hash = createHash("sha256").update(bytes).digest("hex");
    if (entry.sha256 && entry.sha256 !== hash) {
      throw new ArtifactError(
        "protocol",
        `The bytes for "${entry.path}" do not match the published sha256. Nothing was saved.`,
      );
    }
    const content = decodeUtf8(bytes);
    if (content === null) {
      throw new ArtifactError(
        "binary",
        `"${entry.path}" is not valid UTF-8 (${entry.contentType}). This server returns text source only and does not write the file to disk.`,
      );
    }
    const file: ArtifactTextFile = {
      path: entry.path,
      contentType: entry.contentType,
      size: bytes.byteLength,
      content,
    };
    if (entry.sha256) file.sha256 = entry.sha256;
    return file;
  }

  private async download(boot: Boot, path: string, refreshed = false): Promise<Uint8Array> {
    const quoted = quoteRelativePath(path);
    if (!quoted) {
      throw new ArtifactError("invalid_ref", `"${path}" is not a clean relative path inside the artifact.`);
    }
    const token = this.requireAssetToken(boot);
    let denied = false;
    if (boot.allowSource) {
      const source = await this.fetchBytes(contentUrl(this.ref.slug, boot.version, `_src/${quoted}`, token));
      if (source.status === 200 && source.bytes) return source.bytes;
      denied = source.status === 401 || source.status === 403;
      if (source.status !== 404 && !denied) {
        throw new ArtifactError(
          "protocol",
          `Reading "${path}" failed with HTTP ${source.status}. Nothing was saved.`,
        );
      }
    }
    if (denied && !refreshed) {
      const previous = boot.version;
      this.bootPromise = null;
      const again = await this.boot();
      if (again.version !== previous) {
        throw new ArtifactError(
          "protocol",
          `The artifact changed while it was being read (version ${previous}, then ${again.version}). Call the tool again. Nothing was saved.`,
        );
      }
      return this.download(again, path, true);
    }
    const servedPath = path === "index.html" ? "" : quoted;
    const served = await this.fetchBytes(contentUrl(this.ref.slug, boot.version, servedPath, token));
    if (served.status === 401 || served.status === 403) {
      if (!refreshed) {
        const previous = boot.version;
        this.bootPromise = null;
        const again = await this.boot();
        if (again.version !== previous) {
          throw new ArtifactError(
            "protocol",
            `The artifact changed while it was being read (version ${previous}, then ${again.version}). Call the tool again. Nothing was saved.`,
          );
        }
        return this.download(again, path, true);
      }
      throw new ArtifactError(
        "forbidden",
        `Claude refused the file "${path}" (HTTP ${served.status}). This account can see the artifact but not its source. Nothing was saved.`,
      );
    }
    if (served.status !== 200 || !served.bytes) {
      throw new ArtifactError(
        "protocol",
        `Reading "${path}" failed with HTTP ${served.status}. Nothing was saved.`,
      );
    }
    if (path === "index.html") {
      const text = decodeUtf8(served.bytes);
      if (text !== null) return Buffer.from(stripServedPage(text), "utf8");
    }
    return served.bytes;
  }

  private requireAssetToken(boot: Boot): string {
    if (!boot.assetToken) {
      throw new ArtifactError(
        "forbidden",
        "This login cannot read the artifact's files. Claude did not issue a file token (for example a public artifact owned by another organization). Nothing was saved.",
      );
    }
    return boot.assetToken;
  }

  private boot(): Promise<Boot> {
    this.bootPromise ??= this.loadBoot();
    return this.bootPromise;
  }

  private async loadBoot(): Promise<Boot> {
    const url = new URL(`${this.options.apiOrigin ?? API_ORIGIN}/api/frame/${this.ref.slug}`);
    url.searchParams.set("via", "model_read");
    if (this.ref.shareKey) url.searchParams.set("sk", this.ref.shareKey);

    const { status, body } = await this.fetchJson(url);
    if (status === 401) {
      if (!this.authRetried && this.options.refresh) {
        this.authRetried = true;
        const next = await this.options.refresh();
        if (next.trim() && next !== this.accessToken) {
          this.accessToken = next;
          return this.loadBoot();
        }
      }
      throw new ArtifactError(
        "auth",
        "Claude rejected this login (HTTP 401). The artifact API needs the claude.ai OAuth token from `claude /login`, not an ANTHROPIC_API_KEY.",
      );
    }
    if (status === 403 || status === 404) {
      throw new ArtifactError(
        "forbidden",
        `This Claude account cannot open that artifact (HTTP ${status}). The developer running Cursor must already be able to open it on claude.ai. Sharing settings are not changed. Nothing was saved.`,
      );
    }
    if (status < 200 || status >= 300 || !body || typeof body !== "object" || Array.isArray(body)) {
      throw new ArtifactError(
        "protocol",
        `Claude's artifact API returned HTTP ${status}. This server uses an unofficial API that can change. Nothing was saved.`,
      );
    }

    const record = body as Record<string, unknown>;
    const version = record.ver;
    if (typeof version !== "string" || !VERSION_RE.test(version)) {
      throw new ArtifactError(
        "protocol",
        "Claude's artifact API returned a version this server does not understand. Nothing was saved.",
      );
    }
    const assetToken = typeof record.assetToken === "string" && record.assetToken ? record.assetToken : undefined;
    let files: ManifestEntry[];
    if (record.files === undefined) {
      if (!assetToken) {
        throw new ArtifactError(
          "protocol",
          "Claude's artifact API did not return a file list. Nothing was saved.",
        );
      }
      files = await this.filesFromHost(version, assetToken);
    } else {
      const normalized = normalizeFiles(record.files);
      if (!normalized) {
        throw new ArtifactError(
          "protocol",
          "Claude's artifact API returned a file list this server does not understand. Nothing was saved.",
        );
      }
      files = normalized;
    }
    if (files.length === 0) {
      throw new ArtifactError("protocol", "Claude returned no files for this artifact. Nothing was saved.");
    }
    if (typeof record.fileCount === "number" && record.fileCount !== files.length) {
      throw new ArtifactError(
        "protocol",
        "Claude returned an incomplete file list. Nothing was saved.",
      );
    }
    const role = record.perm && typeof record.perm === "object" ? (record.perm as Record<string, unknown>).role : undefined;
    const boot: Boot = {
      version,
      allowSource: record.mode !== "external" || role === "writer",
      files,
    };
    if (assetToken) boot.assetToken = assetToken;
    if (typeof record.title === "string" && record.title.trim()) boot.title = record.title;
    return boot;
  }

  private async filesFromHost(version: string, assetToken: string): Promise<ManifestEntry[]> {
    const response = await this.fetchBytes(contentUrl(this.ref.slug, version, "_files.json", assetToken));
    if (response.status !== 200 || !response.bytes) {
      throw new ArtifactError(
        "protocol",
        `The artifact file list is unavailable (HTTP ${response.status}). Nothing was saved.`,
      );
    }
    const text = decodeUtf8(response.bytes);
    if (text === null) {
      throw new ArtifactError("protocol", "The artifact file list is not valid text. Nothing was saved.");
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(text) as unknown;
    } catch {
      throw new ArtifactError("protocol", "The artifact file list is not valid JSON. Nothing was saved.");
    }
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      throw new ArtifactError("protocol", "The artifact file list has an unexpected shape. Nothing was saved.");
    }
    const record = parsed as Record<string, unknown>;
    if (record.ver !== version || record.narrowed === true) {
      throw new ArtifactError("protocol", "The artifact file list is incomplete or for another version. Nothing was saved.");
    }
    const files = normalizeFiles(record.files);
    if (!files) {
      throw new ArtifactError("protocol", "The artifact file list has an unexpected shape. Nothing was saved.");
    }
    return files;
  }

  private async fetchJson(url: URL): Promise<{ status: number; body: unknown }> {
    const fetchImpl = this.options.fetchImpl ?? globalThis.fetch;
    let response: Response;
    try {
      response = await fetchImpl(url, {
        method: "GET",
        redirect: "error",
        cache: "no-store",
        signal: AbortSignal.timeout(30_000),
        headers: {
          Authorization: `Bearer ${this.accessToken}`,
          "anthropic-beta": OAUTH_BETA,
          Accept: "application/json, application/vnd.ant.frame-refusal+json",
          "X-Frame-CP": "go",
          "User-Agent": USER_AGENT,
        },
      });
    } catch (error) {
      throw new ArtifactError(
        "network",
        `Could not reach Claude's artifact API. ${this.safeError(error)} Nothing was saved.`,
      );
    }
    const text = await response.text();
    if (!text) return { status: response.status, body: null };
    try {
      return { status: response.status, body: JSON.parse(text) as unknown };
    } catch {
      return { status: response.status, body: null };
    }
  }

  private async fetchBytes(url: URL): Promise<{ status: number; bytes: Uint8Array | null }> {
    const fetchImpl = this.options.fetchImpl ?? globalThis.fetch;
    let response: Response;
    try {
      response = await fetchImpl(url, {
        method: "GET",
        redirect: "error",
        cache: "no-store",
        signal: AbortSignal.timeout(30_000),
        headers: {
          Accept: "*/*",
          "User-Agent": USER_AGENT,
        },
      });
    } catch (error) {
      throw new ArtifactError(
        "network",
        `Could not read the artifact file from Claude's content host. ${this.safeError(error)} Nothing was saved.`,
      );
    }
    if (!response.ok) {
      await response.body?.cancel();
      return { status: response.status, bytes: null };
    }
    return { status: response.status, bytes: new Uint8Array(await response.arrayBuffer()) };
  }

  private safeError(error: unknown): string {
    const message = error instanceof Error ? error.message : "unknown network error";
    const secrets = [this.accessToken, this.ref.shareKey ?? ""].filter((secret) => secret.length >= 12);
    return redactSecrets(message, secrets).slice(0, 300);
  }
}

function contentUrl(slug: string, version: string, path: string, assetToken: string): URL {
  const suffix = path ? `/${path}` : "/";
  const url = new URL(`https://${slug}.frame.claudeusercontent.com/_f/${version}${suffix}`);
  url.searchParams.set("__frame_t", assetToken);
  return url;
}

function normalizeFiles(value: unknown): ManifestEntry[] | null {
  if (Array.isArray(value)) {
    const entries: ManifestEntry[] = [];
    for (const item of value) {
      const entry = oneFile(item, undefined);
      if (!entry) return null;
      entries.push(entry);
    }
    return dedupe(entries);
  }
  if (value && typeof value === "object") {
    const entries: ManifestEntry[] = [];
    for (const [path, item] of Object.entries(value)) {
      const entry = oneFile(item, path);
      if (!entry) return null;
      entries.push(entry);
    }
    return dedupe(entries);
  }
  return null;
}

function oneFile(item: unknown, pathFromKey: string | undefined): ManifestEntry | null {
  if (!item || typeof item !== "object" || Array.isArray(item)) return null;
  const record = item as Record<string, unknown>;
  const path = typeof record.path === "string" ? record.path : pathFromKey;
  if (!path || !quoteRelativePath(path)) return null;
  const declared = firstString(record.contentType, record.content_type);
  const contentType = guessContentType(path, declared);
  const entry: ManifestEntry = {
    path,
    contentType,
    ofType: record.src !== null && typeof record.src === "object",
  };
  if (typeof record.size === "number" && Number.isFinite(record.size) && record.size >= 0) {
    entry.size = record.size;
  }
  if (typeof record.sha256 === "string") {
    if (!/^[0-9a-f]{64}$/i.test(record.sha256)) return null;
    entry.sha256 = record.sha256.toLowerCase();
  }
  return entry;
}

function firstString(...values: unknown[]): string | undefined {
  for (const value of values) {
    if (typeof value === "string" && value.trim()) return value;
  }
  return undefined;
}

function dedupe(entries: ManifestEntry[]): ManifestEntry[] | null {
  const seen = new Set<string>();
  const sorted = [...entries].sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  for (const entry of sorted) {
    if (seen.has(entry.path)) return null;
    seen.add(entry.path);
  }
  return sorted;
}

function skip(entry: ManifestEntry, reason: SkippedFile["reason"]): SkippedFile {
  const skipped: SkippedFile = { path: entry.path, reason, contentType: entry.contentType };
  if (entry.size !== undefined) skipped.size = entry.size;
  return skipped;
}

