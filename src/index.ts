#!/usr/bin/env node
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js";
import { createArtifactServer } from "./server.js";

const server = createArtifactServer();
await server.connect(new StdioServerTransport());
