import { ArtifactError } from "./errors.js";

/** Bitcoin base58 alphabet. Claude's 22-character artifact ids use it for the UUID. */
const BASE58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz";

const UUID_RE =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const SHARE_KEY_RE = /^[A-Za-z0-9_-]{16,64}$/;

const EMBEDDED_URL_RE =
  /https:\/\/(?:www\.)?claude\.ai\/(?:code\/)?artifact\/[A-Za-z0-9_-]+(?:\?[^\s#]*)?(?:#[^\s]*)?/gi;

export interface ArtifactRef {
  /** Lowercase UUID used by the artifact API. */
  slug: string;
  /** Share key from ?sk=, when the pasted link has one. Never a login token. */
  shareKey?: string;
  /** Stable link without fragment or share key. */
  canonicalUrl: string;
}

export function parseArtifactRef(input: string): ArtifactRef {
  const raw = unwrap(input);
  if (!raw) {
    throw new ArtifactError(
      "invalid_ref",
      "Missing artifact link. Pass https://claude.ai/artifact/<id>, https://claude.ai/code/artifact/<uuid>, a UUID, or a 22-character id.",
    );
  }

  if (!/\s/.test(raw)) {
    const direct = tryParse(raw);
    if (direct) return direct;
  } else {
    const embedded = raw.match(new RegExp(EMBEDDED_URL_RE.source, "gi")) ?? [];
    const unique = [...new Set(embedded)];
    if (unique.length > 1) {
      throw new ArtifactError(
        "invalid_ref",
        "Several Claude artifact links were passed. Pass one link.",
      );
    }
    if (unique.length === 1) {
      const found = unique[0];
      if (found) {
        const parsed = tryParse(found);
        if (parsed) return parsed;
      }
    }
  }

  throw new ArtifactError(
    "invalid_ref",
    `Not a Claude artifact link or id. Pass https://claude.ai/artifact/<id> or https://claude.ai/code/artifact/<uuid>. A fragment such as #artboard-... is ignored and is not an id.`,
  );
}

function unwrap(input: string): string {
  let value = input.trim();
  if (
    (value.startsWith("<") && value.endsWith(">")) ||
    (value.startsWith('"') && value.endsWith('"')) ||
    (value.startsWith("'") && value.endsWith("'")) ||
    (value.startsWith("`") && value.endsWith("`"))
  ) {
    value = value.slice(1, -1).trim();
  }
  return value;
}

function tryParse(value: string): ArtifactRef | null {
  if (value.includes("://") || value.startsWith("claude.ai/") || value.startsWith("www.claude.ai/")) {
    return parseUrl(value.includes("://") ? value : `https://${value}`);
  }
  const slug = idToSlug(value);
  if (!slug) return null;
  return { slug, canonicalUrl: canonicalUrl(slug) };
}

function parseUrl(value: string): ArtifactRef | null {
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return null;
  }
  if (url.username || url.password) {
    throw new ArtifactError(
      "invalid_ref",
      "The artifact link must not contain a username or password.",
    );
  }
  if (url.protocol !== "https:") {
    throw new ArtifactError("invalid_ref", "The artifact link must be https://claude.ai/...");
  }
  const host = url.hostname.toLowerCase();
  if (host !== "claude.ai" && host !== "www.claude.ai") {
    throw new ArtifactError(
      "invalid_ref",
      "The artifact link must be on claude.ai. Other hosts are refused so the Claude login is not sent elsewhere.",
    );
  }

  const match = /^\/(?:code\/)?artifact\/([^/]+)\/?$/.exec(url.pathname);
  if (!match?.[1]) return null;
  let segment: string;
  try {
    segment = decodeURIComponent(match[1]);
  } catch {
    return null;
  }
  const slug = idToSlug(segment);
  if (!slug) return null;

  // The hash (#artboard-..., #page-...) is only meaningful in the browser. Drop it.
  const shareKey = readShareKey(url);
  const ref: ArtifactRef = { slug, canonicalUrl: canonicalUrl(slug) };
  if (shareKey) ref.shareKey = shareKey;
  return ref;
}

function readShareKey(url: URL): string | undefined {
  if (!url.searchParams.has("sk")) return undefined;
  const key = url.searchParams.get("sk") ?? "";
  if (!SHARE_KEY_RE.test(key)) {
    throw new ArtifactError(
      "invalid_ref",
      "This artifact link has a share key (sk) that is not in the expected form. Copy the link again from Claude. The key is not repeated in this error.",
    );
  }
  return key;
}

function idToSlug(value: string): string | null {
  if (UUID_RE.test(value)) return value.toLowerCase();
  return decodeShortId(value);
}

function decodeShortId(value: string): string | null {
  if (value.length !== 22) return null;
  let number = 0n;
  for (const character of value) {
    const digit = BASE58.indexOf(character);
    if (digit < 0) return null;
    number = number * 58n + BigInt(digit);
  }
  if (number >= 1n << 128n) return null;
  const hex = number.toString(16).padStart(32, "0");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

function canonicalUrl(slug: string): string {
  return `https://claude.ai/code/artifact/${slug}`;
}
