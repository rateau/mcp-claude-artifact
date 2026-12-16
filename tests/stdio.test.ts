import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtemp, readdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";

const repoRoot = fileURLToPath(new URL("..", import.meta.url));
const serverPath = join(repoRoot, "dist", "index.js");
const preload = pathToFileURL(join(repoRoot, "tests", "stdio-mock-preload.mjs")).href;
const UUID = "f4b247fd-1f87-45d4-aa06-1c6fc0a8dfaf";
const SHORT = "XDY9dmBbcMBXqcRvYw8xJ2";
const SHARE = "abcdefghijklmnop";

interface MockCall {
  origin: string;
  pathname: string;
  via: string | null;
  shareKey: "present" | "absent";
  frameToken: "present" | "absent";
  authorization: "present" | "absent";
  fragment: "present" | "absent";
}

function textOf(result: unknown): { text: string; isError: boolean } {
  const record = result as { isError?: boolean; content?: Array<{ type?: string; text?: string }> };
  const text = (record.content ?? [])
    .map((item) => (item.type === "text" ? (item.text ?? "") : ""))
    .join("\n");
  return { text, isError: record.isError === true };
}

function mockCalls(stderr: string): MockCall[] {
  return stderr
    .split("\n")
    .filter((line) => line.startsWith("MOCK_HTTP "))
    .map((line) => JSON.parse(line.slice("MOCK_HTTP ".length)) as MockCall);
}

async function withServer(
  env: Record<string, string>,
  run: (client: Client, stderr: () => string) => Promise<void>,
): Promise<void> {
  let stderr = "";
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: ["--import", preload, serverPath],
    cwd: repoRoot,
    stderr: "pipe",
    env,
  });
  transport.stderr?.on("data", (chunk: Buffer) => {
    stderr += chunk.toString("utf8");
  });
  const client = new Client({ name: "claude-artifact-stdio-test", version: "0.0.0" });
  await client.connect(transport);
  try {
    await run(client, () => stderr);
  } finally {
    await client.close();
  }
}

test("stdio server lists tools and reads mocked design source for both URL forms", { timeout: 20_000 }, async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-artifact-empty-"));
  const home = await mkdtemp(join(tmpdir(), "claude-artifact-home-"));
  const tmpBefore = new Set(await readdir("/tmp"));
  const gitBefore = execFileSync("git", ["status", "--porcelain"], { cwd: repoRoot, encoding: "utf8" });
  try {
    await withServer(
      {
        CLAUDE_CODE_OAUTH_TOKEN: "test-oauth-token",
        CLAUDE_ARTIFACT_MOCK_SCENARIO: "design",
        HOME: home,
        CLAUDE_CONFIG_DIR: home,
        TMPDIR: scratch,
        TMP: scratch,
        TEMP: scratch,
      },
      async (client, stderr) => {
        const listed = await client.listTools();
        const names = listed.tools.map((tool) => tool.name).sort();
        assert.deepEqual(names, ["list_artifact_files", "read_artifact_file", "read_artifact_sources"]);
        const described = JSON.stringify(listed.tools);
        assert.match(described, /claude\.ai\/artifact/);
        assert.match(described, /claude\.ai\/code\/artifact/);
        assert.match(described, /#artboard/);

        const fromShort = await client.callTool({
          name: "list_artifact_files",
          arguments: {
            artifact: `https://claude.ai/artifact/${SHORT}?sk=${SHARE}#artboard-onboarding`,
          },
        });
        const fromCode = await client.callTool({
          name: "list_artifact_files",
          arguments: {
            artifact: `https://claude.ai/code/artifact/${UUID}#artboard-home`,
          },
        });
        const shortText = textOf(fromShort);
        const codeText = textOf(fromCode);
        assert.equal(shortText.isError, false);
        assert.equal(codeText.isError, false);
        assert.match(shortText.text, /project\/canvas\.json/);
        assert.match(shortText.text, /project\/Main\.dc\.html/);
        assert.match(codeText.text, /project\/logo\.png/);
        assert.equal(shortText.text.includes(SHARE), false);
        assert.equal(shortText.text.includes("test-asset-token"), false);
        assert.equal(shortText.text.includes("artboard"), false);

        const one = textOf(
          await client.callTool({
            name: "read_artifact_file",
            arguments: {
              artifact: `https://claude.ai/artifact/${SHORT}#artboard-onboarding`,
              path: "project/canvas.json",
            },
          }),
        );
        assert.equal(one.isError, false);
        assert.match(one.text, /Onboarding/);

        const sourceText = textOf(
          await client.callTool({
            name: "read_artifact_sources",
            arguments: { artifact: `https://claude.ai/code/artifact/${UUID}#artboard-ignored` },
          }),
        );
        assert.equal(sourceText.isError, false);
        assert.match(sourceText.text, /<h1>Onboarding<\/h1>/);
        assert.match(sourceText.text, /"reason": "binary"/);
        assert.match(sourceText.text, /"reason": "of_type"/);
        assert.equal(sourceText.text.includes("editor shell"), false);

        const binary = textOf(
          await client.callTool({
            name: "read_artifact_file",
            arguments: {
              artifact: `https://claude.ai/code/artifact/${UUID}`,
              path: "project/logo.png",
            },
          }),
        );
        assert.equal(binary.isError, true);
        assert.match(binary.text, /binary asset/);
        assert.match(binary.text, /not write the file/);

        const calls = mockCalls(stderr());
        const api = calls.filter((call) => call.origin === "https://api.anthropic.com");
        const content = calls.filter((call) => call.origin.endsWith(".frame.claudeusercontent.com"));
        assert.ok(api.length >= 2);
        assert.ok(content.length >= 1);
        for (const call of api) {
          assert.equal(call.pathname, `/api/frame/${UUID}`);
          assert.equal(call.via, "model_read");
          assert.equal(call.authorization, "present");
          assert.equal(call.fragment, "absent");
          assert.equal(call.pathname.includes("artboard"), false);
        }
        assert.equal(api[0]?.shareKey, "present");
        assert.equal(api.some((call) => call.shareKey === "absent"), true);
        for (const call of content) {
          assert.equal(call.authorization, "absent");
          assert.equal(call.frameToken, "present");
          assert.equal(call.fragment, "absent");
          assert.equal(call.pathname.includes("logo.png"), false);
        }
      },
    );

    assert.deepEqual(await readdir(scratch), []);
    const gitAfter = execFileSync("git", ["status", "--porcelain"], { cwd: repoRoot, encoding: "utf8" });
    assert.equal(gitAfter, gitBefore);
    const added = (await readdir("/tmp")).filter((name) => !tmpBefore.has(name));
    const extracted = added.filter((name) => /zip|dc\.html|canvas|handoff|\.design/i.test(name));
    assert.deepEqual(extracted, []);
  } finally {
    await rm(scratch, { recursive: true, force: true });
    await rm(home, { recursive: true, force: true });
  }
});

test("stdio: an artifact the account cannot open returns an error and writes nothing", { timeout: 20_000 }, async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-artifact-empty-"));
  try {
    await withServer(
      {
        CLAUDE_CODE_OAUTH_TOKEN: "test-oauth-token",
        CLAUDE_ARTIFACT_MOCK_SCENARIO: "forbidden",
        TMPDIR: scratch,
      },
      async (client, stderr) => {
        const result = textOf(
          await client.callTool({
            name: "list_artifact_files",
            arguments: { artifact: `https://claude.ai/code/artifact/${UUID}#artboard-secret` },
          }),
        );
        assert.equal(result.isError, true);
        assert.match(result.text, /cannot open that artifact/);
        assert.match(result.text, /HTTP 403/);
        const calls = mockCalls(stderr());
        assert.equal(calls.length, 1);
        assert.equal(calls[0]?.origin, "https://api.anthropic.com");
        assert.equal(calls[0]?.fragment, "absent");
        assert.equal(calls.some((call) => call.origin.includes("claudeusercontent")), false);
      },
    );
    assert.deepEqual(await readdir(scratch), []);
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
});

test("stdio: missing Claude login is a clear error and does not call the artifact API", { timeout: 20_000 }, async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-artifact-empty-"));
  const home = await mkdtemp(join(tmpdir(), "claude-artifact-home-"));
  try {
    await withServer(
      {
        CLAUDE_CODE_OAUTH_TOKEN: "",
        CLAUDE_ARTIFACT_MOCK_SCENARIO: "design",
        HOME: home,
        CLAUDE_CONFIG_DIR: home,
        TMPDIR: scratch,
      },
      async (client, stderr) => {
        const result = textOf(
          await client.callTool({
            name: "read_artifact_sources",
            arguments: { artifact: `https://claude.ai/artifact/${SHORT}#artboard-1` },
          }),
        );
        assert.equal(result.isError, true);
        assert.match(result.text, /No Claude login found/);
        assert.match(result.text, /claude \/login/);
        assert.match(result.text, /ANTHROPIC_API_KEY/);
        assert.equal(mockCalls(stderr()).length, 0);
      },
    );
    assert.deepEqual(await readdir(scratch), []);
  } finally {
    await rm(scratch, { recursive: true, force: true });
    await rm(home, { recursive: true, force: true });
  }
});
