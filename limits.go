package main

// Text inlined in a tool response. Larger files are reported, not written out.
const maxTextFileBytes int64 = 1_048_576

// Combined text returned by read_artifact_sources.
const maxTextTotalBytes int64 = 4_194_304

const userAgent = "claude-artifact-cursor-mcp/0.1.1"

const apiOrigin = "https://api.anthropic.com"

const oauthBeta = "oauth-2025-04-20"

const serverName = "claude-artifact"
const serverVersion = "0.1.1"
