# mcp-claude-artifact

Stdio MCP server for reading Claude Artifact source files directly in Cursor. Text sources are returned in the tool response and are never written to disk or `/tmp`.

## Install

The easiest option when Go is not installed is a prebuilt binary from [GitHub Releases](https://github.com/rateau/mcp-claude-artifact/releases). Download the archive for your OS, check `checksums.txt`, and put `mcp-claude-artifact` on `PATH`.

With Go:

```bash
go install github.com/rateau/mcp-claude-artifact@latest
```

Or from a checkout:

```bash
git clone https://github.com/rateau/mcp-claude-artifact.git
cd mcp-claude-artifact
go build -o mcp-claude-artifact .
```

## Sign in

```bash
mcp-claude-artifact login
```

A browser opens for Claude OAuth. Credentials are stored for this tool only. An existing `claude auth login` is picked up automatically as well (`CLAUDE_CODE_OAUTH_TOKEN`, the macOS Keychain item `Claude Code-credentials`, or `~/.claude/.credentials.json`, `%USERPROFILE%\.claude\.credentials.json` on Windows). `ANTHROPIC_API_KEY` is not used.

`mcp-claude-artifact status` shows which login is in use. `mcp-claude-artifact logout` removes only this tool's saved credentials.

## Cursor

Add the binary to `~/.cursor/mcp.json` or `.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "claude-artifact": {
      "command": "mcp-claude-artifact"
    }
  }
}
```

With no arguments the binary is the stdio MCP server. `go install` places it in `$(go env GOPATH)/bin`, which must be on `PATH`, or set `command` to the full path. See `examples/cursor-user-mcp.json` and `examples/cursor-user-mcp.windows.json`.

## Tools

- `list_artifact_files` — list the files in an artifact.
- `read_artifact_file` — return one text file. Optional `offset` (1-based start line, default 1) and `limit` (maximum lines) page through a large file. Without them, a file above 1 MB returns an error with the file size and line count and tells you to call again with `offset` and `limit`. Each response stays within 1 MB. The full file is still read in memory, up to 16 MB, and its SHA-256 is checked.
- `read_artifact_sources` — return the artifact's text sources. Optional `paths` (exact paths or glob patterns such as `project/*.dc.html` or `**/*.css`) and `exclude` (glob patterns) select a subset so a large artifact stays under the 4 MB total. `includeTypeFiles` still includes the editor shell. Skipped files are reported. A `too_large` file points at `read_artifact_file` with `offset` and `limit`.

Accepted URLs: `https://claude.ai/artifact/<id>` or `https://claude.ai/code/artifact/<uuid>`. A `#artboard` fragment is ignored. Limits: 1 MB per text response, 4 MB total for `read_artifact_sources`, 16 MB in memory for one file. Binary and oversized files are skipped and never written to disk.
