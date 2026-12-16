# mcp-claude-artifact

Stdio MCP server for reading Claude Artifact source files directly in Cursor. Text sources are returned in the tool response and nothing is written to `/tmp` or disk.

## Prerequisites

- Node.js >= 22
- A Claude Code OAuth login (`claude auth login`). The server reads `CLAUDE_CODE_OAUTH_TOKEN`, the macOS Keychain item `Claude Code-credentials`, or `~/.claude/.credentials.json`. `ANTHROPIC_API_KEY` is not used.

## Install

```bash
git clone https://github.com/rateau/mcp-claude-artifact.git
cd mcp-claude-artifact
npm install
npm run build
```

## Cursor

Add this to `~/.cursor/mcp.json` or `.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "claude-artifact": {
      "type": "stdio",
      "command": "node",
      "args": ["/path/to/mcp-claude-artifact/dist/index.js"]
    }
  }
}
```

## Tools

- `list_artifact_files` — list the files in an artifact.
- `read_artifact_file` — return one text file.
- `read_artifact_sources` — return the artifact's text sources.

Accepted URLs: `https://claude.ai/artifact/<id>` or `https://claude.ai/code/artifact/<uuid>`. A `#artboard` fragment is ignored. Limits: 1 MB per text file, 4 MB total. Binary and oversized files are skipped and never written to disk.
