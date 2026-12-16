import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { keychainAccountFromDump, loadClaudeToken, resetClaudeAuthState, resolveClaudeSession } from "../src/auth.js";
import { listArtifactFiles } from "../src/client.js";
import { ArtifactError } from "../src/errors.js";

const TOKEN = "oauth-access-token-value";

function homeWith(credentials: unknown): string {
  const dir = mkdtempSync(join(tmpdir(), "claude-auth-"));
  writeFileSync(join(dir, ".credentials.json"), JSON.stringify(credentials), "utf8");
  return dir;
}

test("reads CLAUDE_CODE_OAUTH_TOKEN without touching the credentials file", () => {
  const token = loadClaudeToken({
    env: { CLAUDE_CODE_OAUTH_TOKEN: TOKEN, CLAUDE_CONFIG_DIR: "/no/such/claude/config" },
    readKeychain: () => {
      throw new Error("keychain should not be read when the env token is set");
    },
    now: 1_000,
  });
  assert.equal(token, TOKEN);
});

test("reads claudeAiOauth.accessToken from the credentials file", () => {
  const configDir = homeWith({
    claudeAiOauth: {
      accessToken: TOKEN,
      refreshToken: "do-not-return",
      expiresAt: 2_000,
    },
    other: { accessToken: "wrong-token" },
  });
  const token = loadClaudeToken({
    env: { CLAUDE_CONFIG_DIR: configDir },
    readKeychain: () => null,
    now: 1_500,
    platform: "linux",
  });
  assert.equal(token, TOKEN);
});

test("treats a seconds expiresAt as seconds and a past token as expired", () => {
  const futureSeconds = Math.floor(Date.now() / 1000) + 3600;
  const configDir = homeWith({ claudeAiOauth: { accessToken: TOKEN, expiresAt: futureSeconds } });
  assert.equal(
    loadClaudeToken({ env: { CLAUDE_CONFIG_DIR: configDir }, readKeychain: () => null, platform: "linux" }),
    TOKEN,
  );

  const expired = homeWith({ claudeAiOauth: { accessToken: TOKEN, expiresAt: Date.now() - 5_000 } });
  assert.throws(
    () => loadClaudeToken({ env: { CLAUDE_CONFIG_DIR: expired }, readKeychain: () => null, platform: "linux" }),
    (error: unknown) => error instanceof ArtifactError && /expired/.test(error.message) && !error.message.includes(TOKEN),
  );
});

test("an expired keychain login is not replaced by the credentials file", () => {
  const now = Date.now();
  const configDir = homeWith({ claudeAiOauth: { accessToken: "file-token", expiresAt: now + 60_000 } });
  assert.throws(
    () =>
      loadClaudeToken({
        env: { CLAUDE_CONFIG_DIR: configDir },
        now,
        readKeychain: () =>
          JSON.stringify({ claudeAiOauth: { accessToken: "keychain-token", expiresAt: now - 10_000 } }),
      }),
    (error: unknown) =>
      error instanceof ArtifactError && /expired/.test(error.message) && !error.message.includes("file-token"),
  );
});

test("missing login names what to do and does not invent a token", () => {
  assert.throws(
    () =>
      loadClaudeToken({
        env: { CLAUDE_CONFIG_DIR: "/no/such/claude/config", CLAUDE_CODE_OAUTH_TOKEN: "  " },
        readKeychain: () => null,
        platform: "linux",
      }),
    (error: unknown) =>
      error instanceof ArtifactError &&
      error.code === "auth" &&
      /claude \/login/.test(error.message) &&
      /ANTHROPIC_API_KEY/.test(error.message) &&
      /cookies/.test(error.message),
  );
});

const NOW = 1_800_000_000_000;
const CLIENT_ID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e";
const OLD_ACCESS = "old-access-token-value";
const OLD_REFRESH = "old-refresh-token-value";
const NEW_ACCESS = "new-access-token-value";
const NEW_REFRESH = "new-refresh-token-value";

function tokenResponse(): Response {
  return new Response(
    JSON.stringify({ access_token: NEW_ACCESS, refresh_token: NEW_REFRESH, expires_in: 28800 }),
    { status: 200, headers: { "content-type": "application/json" } },
  );
}

test("an expired credentials file is refreshed and stored beside itself", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: {
      accessToken: OLD_ACCESS,
      refreshToken: OLD_REFRESH,
      expiresAt: NOW - 60_000,
      scopes: ["user:inference"],
    },
  });
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  const fetchImpl: typeof fetch = async (input, init) => {
    calls.push({ url: String(input), init });
    return tokenResponse();
  };
  const session = await resolveClaudeSession({
    env: { CLAUDE_CONFIG_DIR: configDir },
    readKeychain: () => null,
    platform: "linux",
    now: NOW,
    fetchImpl,
  });
  assert.equal(session.accessToken, NEW_ACCESS);
  assert.equal(calls.length, 1);
  assert.equal(calls[0]?.url, "https://platform.claude.com/v1/oauth/token");
  assert.equal(calls[0]?.init?.method, "POST");
  assert.equal(calls[0]?.init?.redirect, "error");
  const headers = calls[0]?.init?.headers as Record<string, string>;
  assert.equal(headers.Authorization, undefined);
  const body = JSON.parse(String(calls[0]?.init?.body)) as {
    grant_type: string;
    refresh_token: string;
    client_id: string;
    scope?: string;
  };
  assert.equal(body.grant_type, "refresh_token");
  assert.equal(body.refresh_token, OLD_REFRESH);
  assert.equal(body.client_id, CLIENT_ID);
  assert.equal(body.scope, "user:inference");

  const file = join(configDir, ".credentials.json");
  const saved = JSON.parse(readFileSync(file, "utf8")) as {
    claudeAiOauth: { accessToken: string; refreshToken: string; expiresAt: number; scopes: string[] };
  };
  assert.equal(saved.claudeAiOauth.accessToken, NEW_ACCESS);
  assert.equal(saved.claudeAiOauth.refreshToken, NEW_REFRESH);
  assert.equal(saved.claudeAiOauth.scopes[0], "user:inference");
  assert.equal(saved.claudeAiOauth.expiresAt, NOW + 28_800_000);
  assert.equal(statSync(file).mode & 0o777, 0o600);
  assert.deepEqual(readdirSync(configDir), [".credentials.json"]);
  assert.equal(readFileSync(file, "utf8").includes(OLD_REFRESH), false);
});

test("a token that is still valid is not refreshed", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: { accessToken: OLD_ACCESS, refreshToken: OLD_REFRESH, expiresAt: NOW + 10 * 60_000 },
  });
  const session = await resolveClaudeSession({
    env: { CLAUDE_CONFIG_DIR: configDir },
    readKeychain: () => null,
    platform: "linux",
    now: NOW,
    fetchImpl: async () => {
      throw new Error("refresh should not run");
    },
  });
  assert.equal(session.accessToken, OLD_ACCESS);
});

test("a token inside the expiry window is refreshed before the artifact call", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: { accessToken: OLD_ACCESS, refreshToken: OLD_REFRESH, expiresAt: NOW + 30_000 },
  });
  const seen: string[] = [];
  const fetchImpl: typeof fetch = async (input, init) => {
    const url = String(input);
    seen.push(url);
    if (url.startsWith("https://platform.claude.com/")) return tokenResponse();
    const headers = init?.headers as Record<string, string>;
    assert.equal(headers.Authorization, `Bearer ${NEW_ACCESS}`);
    assert.equal(String(init?.body ?? "").includes(OLD_REFRESH), false);
    assert.equal(url.includes(OLD_REFRESH), false);
    return new Response(
      JSON.stringify({
        ver: "1789541006-9f63",
        assetToken: "asset-test-token",
        mode: "owner",
        fileCount: 1,
        files: [{ path: "project/canvas.json", contentType: "application/json", size: 2, sha256: "ab".repeat(32) }],
      }),
      { status: 200 },
    );
  };
  const session = await resolveClaudeSession({
    env: { CLAUDE_CONFIG_DIR: configDir },
    readKeychain: () => null,
    platform: "linux",
    now: NOW,
    fetchImpl,
  });
  const listing = await listArtifactFiles("f4b247fd-1f87-45d4-aa06-1c6fc0a8dfaf", {
    token: session.accessToken,
    fetchImpl,
  });
  assert.equal(listing.files[0]?.path, "project/canvas.json");
  assert.equal(seen[0], "https://platform.claude.com/v1/oauth/token");
  assert.equal(seen.filter((url) => url.includes("platform.claude.com")).length, 1);
});

test("CLAUDE_CODE_OAUTH_TOKEN is not refreshed and does not touch the file", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: { accessToken: OLD_ACCESS, refreshToken: OLD_REFRESH, expiresAt: 1 },
  });
  const before = readFileSync(join(configDir, ".credentials.json"), "utf8");
  const session = await resolveClaudeSession({
    env: { CLAUDE_CODE_OAUTH_TOKEN: "env-access-token-value", CLAUDE_CONFIG_DIR: configDir },
    readKeychain: () => {
      throw new Error("keychain should not be read");
    },
    now: NOW,
    fetchImpl: async () => {
      throw new Error("refresh should not run");
    },
  });
  assert.equal(session.accessToken, "env-access-token-value");
  assert.equal(session.refresh, undefined);
  assert.equal(readFileSync(join(configDir, ".credentials.json"), "utf8"), before);
});

test("an expired keychain login is refreshed in the keychain and the file is left alone", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: { accessToken: "file-access-token-value", refreshToken: "file-refresh-token-value", expiresAt: 9_000_000_000_000 },
  });
  let written = "";
  let account = "";
  const fetchImpl: typeof fetch = async (_input, init) => {
    const headers = init?.headers as Record<string, string>;
    assert.equal(headers.Authorization, undefined);
    const body = JSON.parse(String(init?.body)) as { refresh_token: string };
    assert.equal(body.refresh_token, "keychain-refresh-token-value");
    return new Response(
      JSON.stringify({ access_token: "keychain-new-access-token", refresh_token: "keychain-new-refresh-token", expires_in: 100 }),
      { status: 200 },
    );
  };
  const session = await resolveClaudeSession({
    env: { CLAUDE_CONFIG_DIR: configDir },
    platform: "darwin",
    now: NOW,
    readKeychain: () =>
      JSON.stringify({
        claudeAiOauth: {
          accessToken: "keychain-access-token-value",
          refreshToken: "keychain-refresh-token-value",
          expiresAt: NOW - 60_000,
          scopes: ["user:profile"],
        },
      }),
    writeKeychain: (itemAccount, json) => {
      account = itemAccount;
      written = json;
    },
    fetchImpl,
  });
  assert.equal(session.accessToken, "keychain-new-access-token");
  assert.equal(account, configDir);
  const saved = JSON.parse(written) as { claudeAiOauth: { accessToken: string; refreshToken: string; scopes: string[] } };
  assert.equal(saved.claudeAiOauth.accessToken, "keychain-new-access-token");
  assert.equal(saved.claudeAiOauth.refreshToken, "keychain-new-refresh-token");
  assert.equal(saved.claudeAiOauth.scopes[0], "user:profile");
  assert.equal(written.includes("keychain-refresh-token-value"), false);
  const file = JSON.parse(readFileSync(join(configDir, ".credentials.json"), "utf8")) as {
    claudeAiOauth: { accessToken: string };
  };
  assert.equal(file.claudeAiOauth.accessToken, "file-access-token-value");
});

test("a refused refresh does not echo the token and is not retried", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: { accessToken: OLD_ACCESS, refreshToken: OLD_REFRESH, expiresAt: NOW - 60_000 },
  });
  let calls = 0;
  await assert.rejects(
    () =>
      resolveClaudeSession({
        env: { CLAUDE_CONFIG_DIR: configDir },
        readKeychain: () => null,
        platform: "linux",
        now: NOW,
        fetchImpl: async () => {
          calls += 1;
          return new Response(JSON.stringify({ error: "invalid_grant", refresh_token: OLD_REFRESH, access_token: OLD_ACCESS }), {
            status: 400,
          });
        },
      }),
    (error: unknown) => {
      assert.ok(error instanceof ArtifactError);
      assert.match(error.message, /invalid_grant/);
      assert.equal(error.message.includes(OLD_REFRESH), false);
      assert.equal(error.message.includes(OLD_ACCESS), false);
      return true;
    },
  );
  assert.equal(calls, 1);
  const saved = readFileSync(join(configDir, ".credentials.json"), "utf8");
  assert.equal(saved.includes(OLD_REFRESH), true);
});

test("invalid_grant uses a newer login written by Claude Code and does not overwrite it", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: { accessToken: OLD_ACCESS, refreshToken: OLD_REFRESH, expiresAt: NOW - 60_000 },
  });
  const fetchImpl: typeof fetch = async () => {
    writeFileSync(
      join(configDir, ".credentials.json"),
      JSON.stringify({
        claudeAiOauth: {
          accessToken: "other-access-token-value",
          refreshToken: "other-refresh-token-value",
          expiresAt: 9_000_000_000_000,
        },
      }),
      "utf8",
    );
    return new Response(JSON.stringify({ error: "invalid_grant", refresh_token: OLD_REFRESH }), { status: 400 });
  };
  const session = await resolveClaudeSession({
    env: { CLAUDE_CONFIG_DIR: configDir },
    readKeychain: () => null,
    platform: "linux",
    now: NOW,
    fetchImpl,
  });
  assert.equal(session.accessToken, "other-access-token-value");
  const saved = JSON.parse(readFileSync(join(configDir, ".credentials.json"), "utf8")) as {
    claudeAiOauth: { refreshToken: string };
  };
  assert.equal(saved.claudeAiOauth.refreshToken, "other-refresh-token-value");
});

test("a network failure during refresh is not retried and drops the token", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: { accessToken: OLD_ACCESS, refreshToken: OLD_REFRESH, expiresAt: NOW - 60_000 },
  });
  let calls = 0;
  await assert.rejects(
    () =>
      resolveClaudeSession({
        env: { CLAUDE_CONFIG_DIR: configDir },
        readKeychain: () => null,
        platform: "linux",
        now: NOW,
        fetchImpl: async () => {
          calls += 1;
          throw new Error(`socket hang up refresh_token=${OLD_REFRESH}`);
        },
      }),
    (error: unknown) => {
      assert.ok(error instanceof ArtifactError);
      assert.equal(error.message.includes(OLD_REFRESH), false);
      assert.match(error.message, /not retried/);
      return true;
    },
  );
  assert.equal(calls, 1);
});

test("two refreshes of the same login share one token request", async () => {
  resetClaudeAuthState();
  const configDir = homeWith({
    claudeAiOauth: { accessToken: OLD_ACCESS, refreshToken: OLD_REFRESH, expiresAt: NOW - 60_000 },
  });
  let calls = 0;
  let release: () => void = () => {};
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  const fetchImpl: typeof fetch = async () => {
    calls += 1;
    await gate;
    return tokenResponse();
  };
  const options = {
    env: { CLAUDE_CONFIG_DIR: configDir },
    readKeychain: () => null,
    platform: "linux" as const,
    now: NOW,
    fetchImpl,
  };
  const pending = Promise.all([resolveClaudeSession(options), resolveClaudeSession(options)]);
  release();
  const [first, second] = await pending;
  assert.equal(calls, 1);
  assert.equal(first.accessToken, NEW_ACCESS);
  assert.equal(second.accessToken, NEW_ACCESS);
});

test("windows reads the user-profile credentials file and does not open the macOS keychain", () => {
  assert.throws(
    () =>
      loadClaudeToken({
        env: {},
        home: "C:/Users/dev",
        platform: "win32",
      }),
    (error: unknown) => {
      assert.ok(error instanceof ArtifactError);
      assert.match(error.message, /USERPROFILE/);
      assert.match(error.message, /C:\/Users\/dev[/\\]\.claude[/\\]\.credentials\.json/);
      assert.equal(error.message.includes("Keychain"), false);
      return true;
    },
  );
});

test("a keychain dump yields the item account and not a password", () => {
  const dump = [
    'keychain: "/Users/dev/Library/Keychains/login.keychain-db"',
    'attributes:',
    '"svce"<blob>="Claude Code-credentials"',
    '"acct"<blob>="/Users/dev/.claude"',
  ].join("\n");
  assert.equal(keychainAccountFromDump(dump), "/Users/dev/.claude");
  assert.equal(keychainAccountFromDump("no account here"), null);
});
