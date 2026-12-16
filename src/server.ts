import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { z } from "zod";
import { resolveClaudeSession, type ClaudeSession, type LoadTokenOptions } from "./auth.js";
import { listArtifactFiles, readArtifactFile, readArtifactSources, type ArtifactClientOptions } from "./client.js";
import { ArtifactError, redactSecrets } from "./errors.js";
import { MAX_TEXT_FILE_BYTES, MAX_TEXT_TOTAL_BYTES } from "./limits.js";

export interface ArtifactServerDeps {
  fetchImpl?: typeof fetch;
  resolveSession?: (options?: LoadTokenOptions) => Promise<ClaudeSession> | ClaudeSession;
  tokenOptions?: LoadTokenOptions;
}

const ARTIFACT = z
  .string()
  .min(1)
  .describe(
    "Claude artifact URL or id. Accepts https://claude.ai/artifact/<id>, https://claude.ai/code/artifact/<uuid>, a bare UUID, or a 22-character id. A #artboard-... fragment is ignored.",
  );

export function createArtifactServer(deps: ArtifactServerDeps = {}): McpServer {
  const server = new McpServer({
    name: "claude-artifact",
    version: "0.1.1",
  });

  const clientOptions = async (): Promise<ArtifactClientOptions> => {
    const session = await (deps.resolveSession ?? resolveClaudeSession)({
      ...deps.tokenOptions,
      ...(deps.fetchImpl ? { fetchImpl: deps.fetchImpl } : {}),
    });
    return {
      token: session.accessToken,
      ...(session.refresh ? { refresh: session.refresh } : {}),
      ...(deps.fetchImpl ? { fetchImpl: deps.fetchImpl } : {}),
    };
  };

  server.registerTool(
    "list_artifact_files",
    {
      title: "List Claude artifact files",
      description: [
        "List the source files of a Claude artifact the signed-in developer can already open.",
        "Returns paths, sizes, content types, sha256, and whether each file is text or a binary asset.",
        "Design artifacts usually include project/canvas.json and project/*.dc.html artboards.",
        "Files marked ofType belong to Claude's editor shell, not the design.",
        "Does not write a zip, a temp file, or anything into the repository. Binary bytes are not returned.",
      ].join(" "),
      inputSchema: { artifact: ARTIFACT },
    },
    async ({ artifact }) => run(async () => listArtifactFiles(artifact, await clientOptions())),
  );

  server.registerTool(
    "read_artifact_file",
    {
      title: "Read one Claude artifact file",
      description: [
        "Return the UTF-8 source of one file in a Claude artifact, inside this tool response.",
        "Use a path from list_artifact_files, such as project/canvas.json or project/Main.dc.html.",
        `Text files above ${MAX_TEXT_FILE_BYTES} bytes are refused.`,
        "Binary assets (images, fonts, video, PDF) are refused and are not written to disk.",
      ].join(" "),
      inputSchema: {
        artifact: ARTIFACT,
        path: z.string().min(1).describe("Published path inside the artifact, for example project/canvas.json."),
      },
    },
    async ({ artifact, path }) => run(async () => readArtifactFile(artifact, path, await clientOptions())),
  );

  server.registerTool(
    "read_artifact_sources",
    {
      title: "Read Claude artifact text sources",
      description: [
        "Return the text source of the artifact's own files in this tool response.",
        "For a Design artifact that is project/canvas.json plus the project/*.dc.html artboards.",
        "Type-owned editor files such as index.html are omitted unless includeTypeFiles is true.",
        "Binary assets are listed under skipped and are not inlined.",
        `At most ${MAX_TEXT_FILE_BYTES} bytes per file and ${MAX_TEXT_TOTAL_BYTES} bytes in total.`,
        "Use this when the user pastes a Claude artifact link and asks for the design source or to implement the design in the current repository.",
        "This tool does not modify the repository. Implementing the design is a later edit in the project, using the source returned here.",
      ].join(" "),
      inputSchema: {
        artifact: ARTIFACT,
        includeTypeFiles: z
          .boolean()
          .optional()
          .describe("When true, also return text files that belong to the artifact type (the editor shell). Default false."),
      },
    },
    async ({ artifact, includeTypeFiles }) =>
      run(async () => readArtifactSources(artifact, includeTypeFiles === true, await clientOptions())),
  );

  return server;
}

async function run(work: () => Promise<unknown>) {
  try {
    const value = await work();
    return {
      content: [{ type: "text" as const, text: JSON.stringify(value, null, 2) }],
    };
  } catch (error) {
    const message =
      error instanceof ArtifactError
        ? redactSecrets(error.message)
        : redactSecrets(
            `Unexpected error while reading the artifact. No files were written. ${error instanceof Error ? error.message : "unknown error"}`,
          ).slice(0, 500);
    return {
      isError: true,
      content: [{ type: "text" as const, text: message }],
    };
  }
}
