# mcp-claude-artifact

Stdio MCP server for reading Claude Artifact source files directly in Cursor. Text sources are returned in the tool response and nothing is written to `/tmp` or disk.

## Prerequisites

- Go 1.22 or later
- A Claude Code OAuth login (`claude auth login`). The server reads `CLAUDE_CODE_OAUTH_TOKEN`, the macOS Keychain item `Claude Code-credentials`, or `~/.claude/.credentials.json` (`%USERPROFILE%\.claude\.credentials.json` on Windows). `ANTHROPIC_API_KEY` is not used.

## Install

```bash
go install github.com/rateau/mcp-claude-artifact@latest
```

Or from a checkout:

```bash
git clone https://github.com/rateau/mcp-claude-artifact.git
cd mcp-claude-artifact
go build -o mcp-claude-artifact .
```

## Cursor

Add this to `~/.cursor/mcp.json` or `.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "claude-artifact": {
      "command": "mcp-claude-artifact"
    }
  }
}
```

`go install` places the binary in `$(go env GOPATH)/bin`. That directory must be on `PATH`, or set `command` to the binary's full path. See `examples/cursor-user-mcp.json` and `examples/cursor-user-mcp.windows.json`.

## Tools

- `list_artifact_files` — list the files in an artifact.
- `read_artifact_file` — return one text file.
- `read_artifact_sources` — return the artifact's text sources.

Accepted URLs: `https://claude.ai/artifact/<id>` or `https://claude.ai/code/artifact/<uuid>`. A `#artboard` fragment is ignored. Limits: 1 MB per text file, 4 MB total. Binary and oversized files are skipped and never written to disk.
