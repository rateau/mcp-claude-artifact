import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import test from "node:test";
import { listArtifactFiles, readArtifactFile, readArtifactSources } from "../src/client.js";
import { ArtifactError } from "../src/errors.js";
import { stripServedPage } from "../src/html.js";

const UUID = "f4b247fd-1f87-45d4-aa06-1c6fc0a8dfaf";
const SHORT = "XDY9dmBbcMBXqcRvYw8xJ2";
const VERSION = "1789541006-9f63";
const OAUTH = "oauth-test-token";
const ASSET = "asset-test-token";
const SHARE = "abcdefghijklmnop";

const canvas = '{"v":3,"title":"Onboarding"}\n';
const artboard = "<!doctype html><html><body><h1>Welcome</h1></body></html>\n";
const shellSource = "<!doctype html><html><body>shell</body></html>";
const shellServed =
  shellSource +
  "<!-- frame-runtime -->injected<!-- /frame-runtime -->\n" +
  '<script type="application/json" id="__frame_comments__">{"mac":"abc"}</script>';

function sha(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

interface Call {
  url: URL;
  init?: RequestInit;
}

function header(init: RequestInit | undefined, name: string): string | undefined {
  const headers = init?.headers;
  if (!headers || headers instanceof Headers || Array.isArray(headers)) return undefined;
  const record = headers as Record<string, string>;
  return record[name] ?? record[name.toLowerCase()];
}

function files(): Record<string, { body: string; contentType: string; ofType?: boolean; served?: string }> {
  return {
    "project/canvas.json": { body: canvas, contentType: "application/json" },
    "project/Main.dc.html": { body: artboard, contentType: "text/html" },
    "project/logo.png": { body: "PNG", contentType: "image/png" },
    "index.html": { body: shellSource, contentType: "text/html", ofType: true, served: shellServed },
  };
}

function install(options?: { status?: number; omitFiles?: boolean; omitToken?: boolean; srcStatus?: number }) {
  const calls: Call[] = [];
  const known = files();
  const fetchImpl: typeof fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input instanceof URL ? input : input.url);
    calls.push({ url, init });
    if (url.hostname === "api.anthropic.com") {
      if (options?.status) {
        return new Response(JSON.stringify({ error: "no" }), { status: options.status });
      }
      const manifest = Object.entries(known).map(([path, file]) => ({
        path,
        contentType: file.contentType,
        size: Buffer.byteLength(file.body),
        sha256: sha(file.body),
        ...(file.ofType ? { src: { slug: "design-type", ver: "1" } } : {}),
      }));
      const body: Record<string, unknown> = {
        ver: VERSION,
        title: "Onboarding",
        mode: "owner",
        fileCount: manifest.length,
      };
      if (!options?.omitToken) body.assetToken = ASSET;
      if (!options?.omitFiles) body.files = manifest;
      else {
        body.files = undefined;
        delete body.files;
      }
      return new Response(JSON.stringify(body), { status: 200, headers: { "content-type": "application/json" } });
    }
    const prefix = `/_f/${VERSION}/`;
    assert.equal(url.hostname, `${UUID}.frame.claudeusercontent.com`);
    assert.equal(url.searchParams.get("__frame_t"), ASSET);
    const path = url.pathname.startsWith(prefix) ? url.pathname.slice(prefix.length) : "";
    if (path === "_files.json") {
      const map: Record<string, unknown> = {};
      for (const [filePath, file] of Object.entries(known)) {
        map[filePath] = {
          contentType: file.contentType,
          size: Buffer.byteLength(file.body),
          sha256: sha(file.body),
          ...(file.ofType ? { src: { slug: "design-type", ver: "1" } } : {}),
        };
      }
      return new Response(JSON.stringify({ ver: VERSION, files: map }), { status: 200 });
    }
    if (path.startsWith("_src/")) {
      if (options?.srcStatus) return new Response("", { status: options.srcStatus });
      const file = known[decodeURIComponent(path.slice("_src/".length))];
      if (!file) return new Response("", { status: 404 });
      return new Response(file.body, { status: 200, headers: { "content-type": file.contentType } });
    }
    const file = known[path === "" || path === "/" ? "index.html" : decodeURIComponent(path.replace(/\/$/, ""))];
    if (!file) return new Response("", { status: 404 });
    return new Response(file.served ?? file.body, { status: 200, headers: { "content-type": file.contentType } });
  };
  return { calls, fetchImpl };
}

test("both URL forms boot the same artifact and never send the OAuth token to the content host", async () => {
  const mock = install();
  const listed = await listArtifactFiles(`https://claude.ai/artifact/${SHORT}?sk=${SHARE}#artboard-login`, {
    token: OAUTH,
    fetchImpl: mock.fetchImpl,
  });
  await readArtifactFile(`https://claude.ai/code/artifact/${UUID}#artboard-home`, "project/canvas.json", {
    token: OAUTH,
    fetchImpl: mock.fetchImpl,
  });

  assert.equal(listed.slug, UUID);
  assert.equal(listed.title, "Onboarding");
  assert.equal(listed.files.some((file) => file.path === "project/Main.dc.html" && file.text && !file.ofType), true);
  assert.equal(listed.files.some((file) => file.path === "index.html" && file.ofType), true);
  assert.equal(JSON.stringify(listed).includes(ASSET), false);
  assert.equal(JSON.stringify(listed).includes(SHARE), false);
  assert.equal(JSON.stringify(listed).includes("artboard"), false);

  const api = mock.calls.filter((call) => call.url.hostname === "api.anthropic.com");
  const content = mock.calls.filter((call) => call.url.hostname.endsWith(".frame.claudeusercontent.com"));
  assert.ok(api.length >= 1);
  assert.ok(content.length >= 1);
  for (const call of api) {
    assert.equal(call.url.pathname, `/api/frame/${UUID}`);
    assert.equal(call.url.searchParams.get("via"), "model_read");
    assert.equal(call.url.hash, "");
    assert.equal(call.url.href.includes("artboard"), false);
    assert.equal(header(call.init, "Authorization"), `Bearer ${OAUTH}`);
    assert.equal(header(call.init, "anthropic-beta"), "oauth-2025-04-20");
    assert.equal(call.init?.redirect, "error");
  }
  assert.equal(api[0]?.url.searchParams.get("sk"), SHARE);
  assert.equal(api[1]?.url.searchParams.has("sk"), false);
  for (const call of content) {
    assert.equal(header(call.init, "Authorization"), undefined);
    assert.equal(call.url.searchParams.has("__frame_t"), true);
    assert.equal(call.url.href.includes(OAUTH), false);
    assert.equal(call.url.href.includes("artboard"), false);
  }
});

test("read_artifact_sources returns design text and skips binaries and type files", async () => {
  const mock = install();
  const sources = await readArtifactSources(`https://claude.ai/artifact/${SHORT}#artboard-1`, false, {
    token: OAUTH,
    fetchImpl: mock.fetchImpl,
  });
  const paths = sources.files.map((file) => file.path);
  assert.deepEqual(paths, ["project/Main.dc.html", "project/canvas.json"]);
  assert.equal(sources.files.find((file) => file.path === "project/canvas.json")?.content, canvas);
  assert.match(sources.files.find((file) => file.path === "project/Main.dc.html")?.content ?? "", /Welcome/);
  assert.equal(sources.skipped.find((file) => file.path === "project/logo.png")?.reason, "binary");
  assert.equal(sources.skipped.find((file) => file.path === "index.html")?.reason, "of_type");
  assert.equal(mock.calls.some((call) => call.url.pathname.includes("logo.png")), false);
  assert.equal(JSON.stringify(sources).includes(ASSET), false);
});

test("a requested binary file is refused without a download", async () => {
  const mock = install();
  await assert.rejects(
    () => readArtifactFile(`https://claude.ai/code/artifact/${UUID}`, "project/logo.png", { token: OAUTH, fetchImpl: mock.fetchImpl }),
    (error: unknown) => error instanceof ArtifactError && error.code === "binary" && /not write the file/.test(error.message),
  );
  assert.equal(mock.calls.some((call) => call.url.hostname.endsWith(".frame.claudeusercontent.com")), false);
});

test("a 403 from the artifact API does not fetch file bytes", async () => {
  const mock = install({ status: 403 });
  await assert.rejects(
    () => listArtifactFiles(`https://claude.ai/artifact/${SHORT}`, { token: OAUTH, fetchImpl: mock.fetchImpl }),
    (error: unknown) => error instanceof ArtifactError && error.code === "forbidden" && /cannot open/.test(error.message),
  );
  assert.equal(mock.calls.every((call) => call.url.hostname === "api.anthropic.com"), true);
});

test("a 401 says the login was rejected and is not an API key", async () => {
  const mock = install({ status: 401 });
  await assert.rejects(
    () => listArtifactFiles(UUID, { token: OAUTH, fetchImpl: mock.fetchImpl }),
    (error: unknown) => error instanceof ArtifactError && error.code === "auth" && /ANTHROPIC_API_KEY/.test(error.message),
  );
});

test("a sha256 mismatch is refused", async () => {
  const mock = install();
  const original = mock.fetchImpl;
  mock.fetchImpl = async (input, init) => {
    const response = await original(input, init);
    const url = new URL(typeof input === "string" ? input : input instanceof URL ? input : input.url);
    if (url.pathname.endsWith("project/canvas.json")) {
      return new Response(canvas.replace("Onboarding", "Onboardinx"), {
        status: 200,
        headers: { "content-type": "application/json" },
      });
    }
    return response;
  };
  await assert.rejects(
    () => readArtifactFile(UUID, "project/canvas.json", { token: OAUTH, fetchImpl: mock.fetchImpl }),
    (error: unknown) =>
      error instanceof ArtifactError && /sha256/.test(error.message) && !error.message.includes(ASSET),
  );
});

test("missing files on the boot response are loaded from _files.json", async () => {
  const mock = install({ omitFiles: true });
  const listed = await listArtifactFiles(UUID, { token: OAUTH, fetchImpl: mock.fetchImpl });
  assert.equal(listed.files.length, 4);
  assert.ok(mock.calls.some((call) => call.url.pathname.endsWith("/_files.json")));
});

test("served index.html falls back when _src is missing and the host runtime is removed", async () => {
  const mock = install({ srcStatus: 404 });
  const file = await readArtifactFile(UUID, "index.html", { token: OAUTH, fetchImpl: mock.fetchImpl });
  assert.equal(file.content, shellSource);
  assert.equal(stripServedPage(shellServed), shellSource);
});

test("a path outside the manifest is refused", async () => {
  const mock = install();
  await assert.rejects(
    () => readArtifactFile(UUID, "../secrets.env", { token: OAUTH, fetchImpl: mock.fetchImpl }),
    (error: unknown) => error instanceof ArtifactError && error.code === "protocol",
  );
});

test("a 401 refreshes the login once and retries with the new token", async () => {
  let apiCalls = 0;
  const fetchImpl: typeof fetch = async (_input, init) => {
    apiCalls += 1;
    const auth = header(init, "Authorization");
    if (apiCalls === 1) {
      assert.equal(auth, `Bearer ${OAUTH}`);
      return new Response("no", { status: 401 });
    }
    assert.equal(auth, "Bearer refreshed-access-token");
    return new Response(
      JSON.stringify({
        ver: VERSION,
        title: "Onboarding",
        assetToken: ASSET,
        mode: "owner",
        fileCount: 1,
        files: [
          {
            path: "project/canvas.json",
            contentType: "application/json",
            size: Buffer.byteLength(canvas),
            sha256: sha(canvas),
          },
        ],
      }),
      { status: 200 },
    );
  };
  let refreshes = 0;
  const listing = await listArtifactFiles(`https://claude.ai/artifact/${SHORT}?sk=${SHARE}`, {
    token: OAUTH,
    fetchImpl,
    refresh: async () => {
      refreshes += 1;
      return "refreshed-access-token";
    },
  });
  assert.equal(refreshes, 1);
  assert.equal(apiCalls, 2);
  assert.equal(listing.files[0]?.path, "project/canvas.json");
  assert.equal(JSON.stringify(listing).includes(SHARE), false);
  assert.equal(JSON.stringify(listing).includes(ASSET), false);
});

test("a design artboard marked as a generic binary is still text", async () => {
  const fetchImpl: typeof fetch = async () =>
    new Response(
      JSON.stringify({
        ver: VERSION,
        title: "Onboarding",
        assetToken: ASSET,
        mode: "owner",
        fileCount: 1,
        files: [
          {
            path: "project/Main.dc.html",
            contentType: "application/octet-stream",
            size: Buffer.byteLength(artboard),
            sha256: sha(artboard),
          },
        ],
      }),
      { status: 200 },
    );
  const listing = await listArtifactFiles(`https://claude.ai/code/artifact/${UUID}`, { token: OAUTH, fetchImpl });
  assert.equal(listing.files[0]?.path, "project/Main.dc.html");
  assert.equal(listing.files[0]?.contentType, "text/html");
  assert.equal(listing.files[0]?.text, true);
  assert.equal(listing.files[0]?.ofType, false);
});

test("a network error does not include the share key, the OAuth token, or the file token", async () => {
  await assert.rejects(
    () =>
      listArtifactFiles(`https://claude.ai/artifact/${SHORT}?sk=${SHARE}`, {
        token: OAUTH,
        fetchImpl: async () => {
          throw new Error(
            `connect failed https://api.anthropic.com/api/frame/${UUID}?via=model_read&sk=${SHARE} Bearer ${OAUTH} __frame_t=${ASSET}`,
          );
        },
      }),
    (error: unknown) => {
      assert.ok(error instanceof ArtifactError);
      assert.equal(error.message.includes(SHARE), false);
      assert.equal(error.message.includes(OAUTH), false);
      assert.equal(error.message.includes(ASSET), false);
      assert.match(error.message, /\[redacted\]/);
      return true;
    },
  );
});
