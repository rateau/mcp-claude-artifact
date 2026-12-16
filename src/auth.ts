import { execFileSync } from "node:child_process";
import { chmodSync, readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import { ArtifactError, redactSecrets } from "./errors.js";
import { OAUTH_BETA, USER_AGENT } from "./limits.js";

/**
 * Reads the Claude Code login of the developer running Cursor.
 * An expired access token is renewed with the refresh token stored beside it
 * and written back to that same Claude Code credential store.
 * Nothing is written under the project or the system temp directory.
 * CLAUDE_CODE_OAUTH_TOKEN is used as-is: a setup token has no refresh token.
 */

const KEYCHAIN_SERVICE = "Claude Code-credentials";
/** Public OAuth client id shipped in Claude Code. It is not a secret. */
const CLAUDE_CODE_OAUTH_CLIENT_ID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e";
const TOKEN_URL = "https://platform.claude.com/v1/oauth/token";
/** Refresh a minute early so a multi-file read does not expire mid-request. */
const EXPIRY_SKEW_MS = 60_000;
/** Claude Code access tokens last 8 hours when the response omits expires_in. */
const DEFAULT_EXPIRES_IN_SECONDS = 8 * 60 * 60;

export interface LoadTokenOptions {
  env?: NodeJS.ProcessEnv;
  now?: number;
  home?: string;
  /** Test hook. Production reads the macOS Keychain only on darwin. */
  readKeychain?: () => string | null;
  /** Test hook. Production updates the same Keychain item Claude Code uses. */
  writeKeychain?: (account: string, json: string) => void;
  platform?: NodeJS.Platform;
  fetchImpl?: typeof fetch;
  /** Renew even when the stored access token still looks valid. Used after HTTP 401. */
  forceRefresh?: boolean;
}

export interface ClaudeSession {
  accessToken: string;
  /** Present when a stored refresh token can replace a rejected access token. */
  refresh?: () => Promise<string>;
}

interface StoredLogin {
  accessToken: string;
  refreshToken?: string;
  expiresAt?: number;
  refreshExpiresAt?: number;
  source: "env" | "file" | "keychain";
  root?: unknown;
  container?: Record<string, unknown>;
  accessKey?: string;
  refreshKey?: string;
  filePath?: string;
  keychainAccount?: string;
  cacheKey: string;
}

const memory = new Map<string, { accessToken: string; expiresAt: number }>();
const inflight = new Map<string, Promise<string>>();

/** Drops in-process refresh state. Tests use this so one case cannot leak into the next. */
export function resetClaudeAuthState(): void {
  memory.clear();
  inflight.clear();
}

export function loadClaudeToken(options: LoadTokenOptions = {}): string {
  const login = readLogin(options);
  const now = options.now ?? Date.now();
  if (login.source !== "env" && login.expiresAt !== undefined && login.expiresAt <= now) {
    throw new ArtifactError(
      "auth",
      "The Claude login stored on this machine has expired. Run `claude /login`.",
    );
  }
  return login.accessToken;
}

export async function resolveClaudeSession(options: LoadTokenOptions = {}): Promise<ClaudeSession> {
  const now = options.now ?? Date.now();
  const login = readLogin(options);
  if (login.source === "env") return { accessToken: login.accessToken };

  const canRefresh = Boolean(login.refreshToken);
  const cached = memory.get(login.cacheKey);
  if (!options.forceRefresh && cached && cached.expiresAt > now + EXPIRY_SKEW_MS) {
    return sessionFrom(cached.accessToken, options, canRefresh);
  }
  if (!options.forceRefresh && !needsRefresh(login, now)) {
    remember(login.cacheKey, login.accessToken, login.expiresAt ?? now + DEFAULT_EXPIRES_IN_SECONDS * 1000);
    return sessionFrom(login.accessToken, options, canRefresh);
  }
  if (!login.refreshToken) {
    throw new ArtifactError(
      "auth",
      options.forceRefresh
        ? "Claude rejected this login and no refresh token is stored. Run `claude /login`."
        : "The Claude login stored on this machine has expired and has no refresh token. Run `claude /login`.",
    );
  }
  if (login.refreshExpiresAt !== undefined && login.refreshExpiresAt <= now) {
    throw new ArtifactError(
      "auth",
      "The Claude refresh token stored on this machine has expired. Run `claude /login`.",
    );
  }
  const accessToken = await singleFlight(login.cacheKey, () => refreshAndStore(login, options, now));
  return sessionFrom(accessToken, options, true);
}

function sessionFrom(accessToken: string, options: LoadTokenOptions, canRefresh: boolean): ClaudeSession {
  if (!canRefresh) return { accessToken };
  return {
    accessToken,
    refresh: () => resolveClaudeSession({ ...options, forceRefresh: true }).then((session) => session.accessToken),
  };
}

function needsRefresh(login: StoredLogin, now: number): boolean {
  return login.expiresAt !== undefined && login.expiresAt <= now + EXPIRY_SKEW_MS;
}

function remember(key: string, accessToken: string, expiresAt: number): void {
  memory.set(key, { accessToken, expiresAt });
}

function singleFlight(key: string, work: () => Promise<string>): Promise<string> {
  const existing = inflight.get(key);
  if (existing) return existing;
  const promise = work().finally(() => {
    if (inflight.get(key) === promise) inflight.delete(key);
  });
  inflight.set(key, promise);
  return promise;
}

async function refreshAndStore(login: StoredLogin, options: LoadTokenOptions, now: number): Promise<string> {
  if (login.source === "keychain" && !login.keychainAccount) {
    throw new ArtifactError(
      "auth",
      "The Claude login in the macOS Keychain is expired, and this server cannot tell which Keychain item to update. Open Claude Code so it can refresh the login.",
    );
  }
  const fetchImpl = options.fetchImpl ?? globalThis.fetch;
  const refreshToken = login.refreshToken ?? "";
  let response: Response;
  try {
    response = await fetchImpl(TOKEN_URL, {
      method: "POST",
      redirect: "error",
      cache: "no-store",
      signal: AbortSignal.timeout(30_000),
      headers: {
        "content-type": "application/json",
        accept: "application/json",
        "anthropic-beta": OAUTH_BETA,
        "user-agent": USER_AGENT,
      },
      body: JSON.stringify(refreshBody(login, refreshToken)),
    });
  } catch (error) {
    const detail = error instanceof Error ? error.message : "unknown network error";
    throw new ArtifactError(
      "network",
      `Could not refresh the Claude login. The refresh was not retried, because a refresh token can only be used once. ${redactSecrets(detail, [refreshToken, login.accessToken]).slice(0, 200)}`,
    );
  }

  if (!response.ok) {
    const errorCode = await oauthErrorCode(response);
    if (errorCode === "invalid_grant") {
      const latest = reread(login, options);
      const currentNow = options.now ?? Date.now();
      if (latest && latest.accessToken !== login.accessToken && !needsRefresh(latest, currentNow)) {
        remember(login.cacheKey, latest.accessToken, latest.expiresAt ?? currentNow + DEFAULT_EXPIRES_IN_SECONDS * 1000);
        return latest.accessToken;
      }
    }
    const code = errorCode ? ` (${errorCode})` : "";
    throw new ArtifactError(
      "auth",
      `Claude refused to refresh this login${code}. Run \`claude /login\`. The refresh was not retried.`,
    );
  }

  const parsed = await readTokenResponse(response);
  const accessValue = parsed.access_token;
  if (typeof accessValue !== "string" || !accessValue.trim()) {
    throw new ArtifactError(
      "auth",
      "Claude's token endpoint did not return an access token. Run `claude /login`. The refresh was not retried.",
    );
  }
  const accessToken = accessValue;
  const refreshValue = parsed.refresh_token;
  const nextRefresh = typeof refreshValue === "string" && refreshValue.trim() ? refreshValue : refreshToken;
  const expiresValue = parsed.expires_in;
  const expiresIn =
    typeof expiresValue === "number" && Number.isFinite(expiresValue) && expiresValue > 0
      ? expiresValue
      : DEFAULT_EXPIRES_IN_SECONDS;
  const expiresAt = now + expiresIn * 1000;
  applyTokens(login, accessToken, nextRefresh, expiresAt, parsed, now);
  try {
    persist(login, options);
  } catch {
    process.stderr.write(
      "claude-artifact-mcp: the Claude login was refreshed but could not be stored. Run claude /login if the next session fails.\n",
    );
  }
  remember(login.cacheKey, accessToken, expiresAt);
  return accessToken;
}

async function readTokenResponse(response: Response): Promise<Record<string, unknown>> {
  const text = await response.text();
  try {
    const value = JSON.parse(text) as unknown;
    if (!value || typeof value !== "object" || Array.isArray(value)) throw new Error("shape");
    const record = value as Record<string, unknown>;
    if (typeof record.access_token !== "string" || !record.access_token.trim()) throw new Error("token");
    return record;
  } catch {
    throw new ArtifactError(
      "auth",
      "Claude answered the token refresh but the response could not be read. Run `claude /login`. The refresh was not retried.",
    );
  }
}

async function oauthErrorCode(response: Response): Promise<string | undefined> {
  const text = await response.text();
  try {
    const value = JSON.parse(text) as unknown;
    if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
    const error = (value as Record<string, unknown>).error;
    if (typeof error === "string" && /^[a-z0-9_]+$/.test(error)) return error;
  } catch {
    return undefined;
  }
  return undefined;
}

function applyTokens(
  login: StoredLogin,
  accessToken: string,
  refreshToken: string,
  expiresAt: number,
  parsed: Record<string, unknown>,
  now: number,
): void {
  const container = login.container;
  if (!container || !login.accessKey) return;
  container[login.accessKey] = accessToken;
  const refreshKey = login.refreshKey ?? "refreshToken";
  container[refreshKey] = refreshToken;
  container.expiresAt = expiresAt;
  const refreshIn = parsed.refresh_token_expires_in;
  if (typeof refreshIn === "number" && Number.isFinite(refreshIn) && refreshIn > 0) {
    const next = now + refreshIn * 1000;
    if (login.refreshExpiresAt === undefined || next < login.refreshExpiresAt) {
      container.refreshTokenExpiresAt = next;
    }
  }
}

function persist(login: StoredLogin, options: LoadTokenOptions): void {
  const json = `${JSON.stringify(login.root, null, 2)}\n`;
  if (login.source === "file") {
    if (!login.filePath) throw new Error("missing credentials path");
    replaceCredentialsFile(login.filePath, json);
    return;
  }
  if (login.source === "keychain") {
    const write = options.writeKeychain ?? writeMacKeychain;
    write(login.keychainAccount ?? configDirectory(options), json);
  }
}

function replaceCredentialsFile(file: string, json: string): void {
  const temporary = `${file}.${process.pid}.new`;
  try {
    writeFileSync(temporary, json, { encoding: "utf8", mode: 0o600 });
    chmodSync(temporary, 0o600);
    renameSync(temporary, file);
    chmodSync(file, 0o600);
  } catch (error) {
    try {
      unlinkSync(temporary);
    } catch {
      // The temporary file is already gone.
    }
    throw error;
  }
}

function reread(login: StoredLogin, options: LoadTokenOptions): StoredLogin | null {
  try {
    if (login.source === "file" && login.filePath) {
      return parseStored(readFileSync(login.filePath, "utf8"), "file", login.filePath, login.cacheKey);
    }
    if (login.source === "keychain") {
      const read = options.readKeychain ?? (() => readMacKeychain(login.keychainAccount ?? configDirectory(options))?.secret ?? null);
      const blob = read();
      if (!blob?.trim()) return null;
      return parseStored(blob, "keychain", undefined, login.cacheKey, login.keychainAccount);
    }
  } catch {
    return null;
  }
  return null;
}

function readLogin(options: LoadTokenOptions): StoredLogin {
  const env = options.env ?? process.env;
  const fromEnv = env.CLAUDE_CODE_OAUTH_TOKEN?.trim();
  if (fromEnv) return { accessToken: fromEnv, source: "env", cacheKey: "env" };

  const directory = configDirectory(options);
  const filePath = join(directory, ".credentials.json");
  const platform = options.platform ?? process.platform;
  if (options.readKeychain || platform === "darwin") {
    const keychain = options.readKeychain
      ? { secret: options.readKeychain(), account: directory }
      : readMacKeychain(directory);
    if (keychain?.secret?.trim()) {
      return parseStored(keychain.secret, "keychain", undefined, `keychain:${directory}`, keychain.account);
    }
  }

  let text: string;
  try {
    text = readFileSync(filePath, "utf8");
  } catch (error) {
    if (isEnoent(error)) throw missingLogin(filePath, platform);
    throw new ArtifactError("auth", `The Claude credentials file could not be read (${filePath}). Run \`claude /login\`.`);
  }
  return parseStored(text, "file", filePath, `file:${filePath}`);
}

function configDirectory(options: LoadTokenOptions): string {
  const env = options.env ?? process.env;
  const configured = env.CLAUDE_CONFIG_DIR?.trim();
  if (configured) return configured;
  return join(options.home ?? homedir(), ".claude");
}

function missingLogin(filePath: string, platform: NodeJS.Platform): ArtifactError {
  const where =
    platform === "win32"
      ? `On Windows the file is %USERPROFILE%\\.claude\\.credentials.json (${filePath}).`
      : platform === "darwin"
        ? `On macOS the Keychain service "${KEYCHAIN_SERVICE}" is checked first, then ${filePath}.`
        : `On Linux the file is ${filePath}.`;
  return new ArtifactError(
    "auth",
    `No Claude login found. Run \`claude /login\` on this machine, then try again. This server uses that claude.ai OAuth login. ANTHROPIC_API_KEY is a different credential and is not accepted. Browser cookies are not read. ${where}`,
  );
}

function parseStored(
  text: string,
  source: "file" | "keychain",
  filePath?: string,
  cacheKey?: string,
  keychainAccount?: string,
): StoredLogin {
  let root: unknown;
  try {
    root = JSON.parse(text) as unknown;
  } catch {
    throw new ArtifactError(
      "auth",
      source === "keychain"
        ? "The macOS Keychain entry for Claude Code is not valid JSON. Run `claude /login`."
        : "The Claude credentials file is not valid JSON. Run `claude /login`.",
    );
  }
  const found = findAccessToken(root);
  if (!found) {
    throw new ArtifactError(
      "auth",
      source === "keychain"
        ? "The macOS Keychain entry for Claude Code has no access token. Run `claude /login`."
        : "The Claude credentials file has no access token. Run `claude /login`.",
    );
  }
  const login: StoredLogin = {
    accessToken: found.accessToken,
    source,
    root,
    container: found.container,
    accessKey: found.accessKey,
    cacheKey: cacheKey ?? (filePath ? `file:${filePath}` : "keychain"),
  };
  if (found.refreshToken) login.refreshToken = found.refreshToken;
  if (found.refreshKey) login.refreshKey = found.refreshKey;
  if (found.expiresAt !== undefined) login.expiresAt = found.expiresAt;
  if (found.refreshExpiresAt !== undefined) login.refreshExpiresAt = found.refreshExpiresAt;
  if (filePath) login.filePath = filePath;
  if (keychainAccount) login.keychainAccount = keychainAccount;
  return login;
}

interface FoundToken {
  accessToken: string;
  accessKey: string;
  refreshToken?: string;
  refreshKey?: string;
  expiresAt?: number;
  refreshExpiresAt?: number;
  container: Record<string, unknown>;
  rank: number;
}

function findAccessToken(root: unknown): FoundToken | null {
  const found: FoundToken[] = [];
  walk(root, undefined, found);
  found.sort((a, b) => a.rank - b.rank);
  return found[0] ?? null;
}

function walk(value: unknown, parent: string | undefined, found: FoundToken[]): void {
  if (!value || typeof value !== "object") return;
  const record = value as Record<string, unknown>;
  for (const [key, child] of Object.entries(record)) {
    const normalized = normalizeKey(key);
    if (normalized === "accesstoken" && typeof child === "string" && child.trim()) {
      const refresh = findRefresh(record);
      const item: FoundToken = {
        accessToken: child,
        accessKey: key,
        container: record,
        rank: parent === "claudeaioauth" || parent === "oauth" ? 0 : 1,
      };
      if (refresh) {
        item.refreshToken = refresh.value;
        item.refreshKey = refresh.key;
      }
      const expiresAt = expiryOf(record.expiresAt ?? record.expires_at);
      const refreshExpiresAt = expiryOf(record.refreshTokenExpiresAt ?? record.refresh_token_expires_at);
      if (expiresAt !== undefined) item.expiresAt = expiresAt;
      if (refreshExpiresAt !== undefined) item.refreshExpiresAt = refreshExpiresAt;
      found.push(item);
    } else {
      walk(child, normalized, found);
    }
  }
}

function refreshBody(login: StoredLogin, refreshToken: string): Record<string, string> {
  const body: Record<string, string> = {
    grant_type: "refresh_token",
    refresh_token: refreshToken,
    client_id: CLAUDE_CODE_OAUTH_CLIENT_ID,
  };
  const scope = storedScope(login);
  if (scope) body.scope = scope;
  return body;
}

function storedScope(login: StoredLogin): string | undefined {
  const scopes = login.container?.scopes;
  if (!Array.isArray(scopes) || scopes.length === 0) return undefined;
  const clean: string[] = [];
  for (const item of scopes) {
    if (typeof item !== "string" || !/^[A-Za-z0-9:_./-]+$/.test(item)) return undefined;
    clean.push(item);
  }
  return clean.join(" ");
}

function findRefresh(record: Record<string, unknown>): { key: string; value: string } | undefined {
  for (const [key, value] of Object.entries(record)) {
    if (normalizeKey(key) === "refreshtoken" && typeof value === "string" && value.trim()) {
      return { key, value };
    }
  }
  return undefined;
}

function normalizeKey(key: string): string {
  return key.toLowerCase().replaceAll("-", "").replaceAll("_", "");
}

function expiryOf(value: unknown): number | undefined {
  if (typeof value !== "number" || !Number.isFinite(value)) return undefined;
  return value < 1e12 ? value * 1000 : value;
}

function readMacKeychain(accountHint: string): { secret: string; account: string } | null {
  const scoped = readKeychainPassword(accountHint);
  if (scoped) return { secret: scoped, account: accountHint };
  const any = readKeychainPassword(null);
  if (!any) return null;
  const account = discoverKeychainAccount();
  // An empty account means the secret was readable but the item cannot be updated in place.
  // Refresh must stop before calling the token endpoint, or the stored login can be locked out.
  return { secret: any, account: account ?? "" };
}

function readKeychainPassword(account: string | null): string | null {
  try {
    const args = ["find-generic-password", "-s", KEYCHAIN_SERVICE];
    if (account) args.push("-a", account);
    args.push("-w");
    const output = execFileSync("security", args, {
      encoding: "utf8",
      timeout: 15_000,
      stdio: ["ignore", "pipe", "ignore"],
    }).trim();
    return output || null;
  } catch {
    return null;
  }
}

function discoverKeychainAccount(): string | null {
  try {
    const output = execFileSync("security", ["find-generic-password", "-s", KEYCHAIN_SERVICE], {
      encoding: "utf8",
      timeout: 15_000,
      stdio: ["ignore", "pipe", "ignore"],
    });
    return keychainAccountFromDump(output);
  } catch {
    return null;
  }
}

/** Reads the Keychain item account from `security find-generic-password` text. The password is not in that text. */
export function keychainAccountFromDump(output: string): string | null {
  const match = output.match(/"acct"<blob>="((?:\\.|[^"\\])*)"/);
  if (!match?.[1]) return null;
  const account = match[1].replace(/\\(.)/g, "$1");
  return account.trim() ? account : null;
}

function writeMacKeychain(account: string, json: string): void {
  execFileSync(
    "security",
    ["add-generic-password", "-U", "-s", KEYCHAIN_SERVICE, "-a", account, "-w", json],
    { timeout: 15_000, stdio: ["ignore", "pipe", "ignore"] },
  );
}

function isEnoent(error: unknown): boolean {
  return typeof error === "object" && error !== null && "code" in error && error.code === "ENOENT";
}
