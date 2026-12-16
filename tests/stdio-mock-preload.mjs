import { createHash } from "node:crypto";

const scenario = process.env.CLAUDE_ARTIFACT_MOCK_SCENARIO ?? "design";
const slug = "f4b247fd-1f87-45d4-aa06-1c6fc0a8dfaf";
const version = "1789541006-9f63";
const assetToken = "test-asset-token";

const canvas = JSON.stringify({
  v: 3,
  title: "Onboarding",
  boards: { "project/Main.dc.html": { x: 0, y: 0, w: 390, h: 844 } },
});
const artboard = "<!doctype html><html><body><h1>Onboarding</h1></body></html>\n";
const shell = "<!doctype html><html><body>editor shell</body></html>\n";
const png = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

const files = {
  "project/canvas.json": { contentType: "application/json", body: Buffer.from(canvas) },
  "project/Main.dc.html": { contentType: "text/html", body: Buffer.from(artboard) },
  "project/logo.png": { contentType: "image/png", body: png },
  "index.html": {
    contentType: "text/html",
    body: Buffer.from(shell),
    src: { slug: "design-type", ver: "1" },
  },
};

function sha256(body) {
  return createHash("sha256").update(body).digest("hex");
}

function headerMap(headers) {
  const out = {};
  if (!headers) return out;
  if (typeof headers.forEach === "function" && !Array.isArray(headers)) {
    headers.forEach((value, key) => {
      out[key.toLowerCase()] = value;
    });
    return out;
  }
  if (Array.isArray(headers)) {
    for (const [key, value] of headers) out[String(key).toLowerCase()] = String(value);
    return out;
  }
  for (const [key, value] of Object.entries(headers)) out[key.toLowerCase()] = String(value);
  return out;
}

function logCall(url, headers) {
  console.error(
    `MOCK_HTTP ${JSON.stringify({
      origin: url.origin,
      pathname: url.pathname,
      via: url.searchParams.get("via"),
      shareKey: url.searchParams.has("sk") ? "present" : "absent",
      frameToken: url.searchParams.has("__frame_t") ? "present" : "absent",
      authorization: headers.authorization ? "present" : "absent",
      fragment: url.hash ? "present" : "absent",
    })}`,
  );
}

function json(status, body) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });
}

globalThis.fetch = async (input, init) => {
  const url = new URL(typeof input === "string" ? input : input instanceof URL ? input : input.url);
  const headers = headerMap(init?.headers);
  logCall(url, headers);

  if (url.hostname === "api.anthropic.com") {
    if (scenario === "unauthorized") return json(401, { error: "unauthorized" });
    if (scenario === "forbidden") return json(403, { error: "forbidden" });
    if (headers.authorization !== "Bearer test-oauth-token") return json(401, { error: "unauthorized" });
    if (url.pathname !== `/api/frame/${slug}`) return json(404, { error: "not-found" });
    return json(200, {
      ver: version,
      title: "Onboarding",
      assetToken,
      mode: "owner",
      fileCount: Object.keys(files).length,
      files: Object.entries(files).map(([path, file]) => ({
        path,
        contentType: file.contentType,
        size: file.body.length,
        sha256: sha256(file.body),
        ...(file.src ? { src: file.src } : {}),
      })),
    });
  }

  if (url.hostname === `${slug}.frame.claudeusercontent.com`) {
    const prefix = `/_f/${version}/_src/`;
    if (!url.pathname.startsWith(prefix)) return json(404, { error: "unexpected-content-path" });
    const path = decodeURIComponent(url.pathname.slice(prefix.length));
    const file = files[path];
    if (!file) return new Response("", { status: 404 });
    return new Response(file.body, {
      status: 200,
      headers: { "content-type": file.contentType },
    });
  }

  return json(404, { error: "unexpected-host" });
};
