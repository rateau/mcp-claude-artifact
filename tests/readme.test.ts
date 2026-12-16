import assert from "node:assert/strict";
import { readFileSync, readdirSync, readFileSync as read } from "node:fs";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { MAX_TEXT_FILE_BYTES, MAX_TEXT_TOTAL_BYTES } from "../src/limits.js";

const repoRoot = fileURLToPath(new URL("..", import.meta.url));

test("the README names the tools, the limits, and the install constraints", () => {
  const readme = readFileSync(join(repoRoot, "README.md"), "utf8");
  for (const name of ["list_artifact_files", "read_artifact_file", "read_artifact_sources"]) {
    assert.match(readme, new RegExp(name));
  }
  assert.match(readme, /claude\.ai\/artifact/);
  assert.match(readme, /claude\.ai\/code\/artifact/);
  assert.match(readme, /#artboard/);
  assert.match(readme, new RegExp(`${MAX_TEXT_FILE_BYTES / (1024 * 1024)} MB`));
  assert.match(readme, new RegExp(`${MAX_TEXT_TOTAL_BYTES / (1024 * 1024)} MB`));
  assert.equal(MAX_TEXT_FILE_BYTES, 1_048_576);
  assert.equal(MAX_TEXT_TOTAL_BYTES, 4_194_304);
  assert.match(readme, /CLAUDE_CODE_OAUTH_TOKEN/);
  assert.match(readme, /Claude Code-credentials/);
  assert.match(readme, /\.credentials\.json/);
  assert.match(readme, /ANTHROPIC_API_KEY/);
  assert.match(readme, /claude auth login/);
  assert.match(readme, /Node\.js >= 22/);
  assert.match(readme, /npm run build/);
  assert.match(readme, /github\.com\/rateau\/mcp-claude-artifact/);
  assert.match(readme, /\.cursor\/mcp\.json/);
  assert.match(readme, /\/path\/to\/mcp-claude-artifact\/dist\/index\.js/);
  assert.match(readme, /\/tmp/);
  assert.match(readme, /never written to disk/);
  assert.doesNotMatch(readme, /\/Users\/|sk-ant-|non officielle|rafraîchit/);

  const projectConfig = readFileSync(join(repoRoot, ".cursor/mcp.json"), "utf8");
  assert.match(projectConfig, /\$\{workspaceFolder\}/);
  assert.match(projectConfig, /dist/);
  assert.match(projectConfig, /index\.js/);
  assert.doesNotMatch(projectConfig, /ABSOLUTE|\/Users\/|\/chemin\/absolu/);
  const userConfig = readFileSync(join(repoRoot, "examples/cursor-user-mcp.json"), "utf8");
  assert.match(userConfig, /\$\{env:HOME\}[/\\]\.cursor[/\\]tools[/\\]claude-artifact-mcp/);
  const windowsConfig = readFileSync(join(repoRoot, "examples/cursor-user-mcp.windows.json"), "utf8");
  assert.match(windowsConfig, /\$\{env:USERPROFILE\}/);
});

test("the server source does not archive artifacts or write under the system temp directory", () => {
  const srcDir = join(repoRoot, "src");
  const files = readdirSync(srcDir).filter((name) => name.endsWith(".ts"));
  const writers = files.filter((name) => /writeFile|createWriteStream/.test(read(join(srcDir, name), "utf8")));
  assert.deepEqual(writers, ["auth.ts"]);
  const combined = files.map((name) => read(join(srcDir, name), "utf8")).join("\n");
  assert.doesNotMatch(combined, /unzip|adm-zip|extract-zip|mkdtemp|\/tmp/);
});
