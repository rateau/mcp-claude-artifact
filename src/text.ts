const TEXT_TYPES = new Set([
  "text/html",
  "text/css",
  "text/plain",
  "text/markdown",
  "text/csv",
  "text/javascript",
  "application/javascript",
  "application/json",
  "application/manifest+json",
  "application/xml",
  "text/xml",
  "image/svg+xml",
]);

const EXTENSION_TYPES: Record<string, string> = {
  ".html": "text/html",
  ".css": "text/css",
  ".js": "text/javascript",
  ".mjs": "text/javascript",
  ".json": "application/json",
  ".txt": "text/plain",
  ".md": "text/markdown",
  ".csv": "text/csv",
  ".xml": "application/xml",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".gif": "image/gif",
  ".webp": "image/webp",
  ".woff": "font/woff",
  ".woff2": "font/woff2",
  ".pdf": "application/pdf",
};

export function baseContentType(contentType: string): string {
  return contentType.split(";")[0]?.trim().toLowerCase() ?? "";
}

export function isTextType(contentType: string): boolean {
  const base = baseContentType(contentType);
  if (!base) return false;
  if (TEXT_TYPES.has(base) || base.startsWith("text/")) return true;
  return base.endsWith("+json") || base.endsWith("+xml");
}

export function guessContentType(path: string, declared?: string): string {
  const fromExtension = extensionType(path);
  const base = declared ? baseContentType(declared) : "";
  // Design artboards are project/*.dc.html. A generic or unknown manifest type
  // must not hide them. An explicit image, font, audio, video, or PDF type wins.
  if (fromExtension && isGeneric(base)) return fromExtension;
  if (fromExtension && isTextType(fromExtension) && !isExplicitBinary(base)) {
    if (declared && base && isTextType(base)) return declared;
    return fromExtension;
  }
  if (declared && base) return declared;
  return fromExtension ?? "application/octet-stream";
}

function extensionType(path: string): string | undefined {
  const slash = path.lastIndexOf("/");
  const dot = path.lastIndexOf(".");
  if (dot <= slash) return undefined;
  return EXTENSION_TYPES[path.slice(dot).toLowerCase()];
}

function isGeneric(base: string): boolean {
  return !base || base === "application/octet-stream" || base === "binary/octet-stream";
}

function isExplicitBinary(base: string): boolean {
  if (!base || isGeneric(base) || base === "image/svg+xml") return false;
  if (base.startsWith("text/") || base.endsWith("+xml") || base.endsWith("+json")) return false;
  if (base.startsWith("image/") || base.startsWith("font/") || base.startsWith("audio/") || base.startsWith("video/")) {
    return true;
  }
  return base === "application/pdf" || base === "application/zip" || base === "application/gzip" || base === "application/wasm";
}

/** A published path Claude can serve, or null when it could escape the artifact. */
export function quoteRelativePath(path: string): string | null {
  if (!path || Buffer.byteLength(path) > 512) return null;
  if (path.includes("\\") || path.includes("%")) return null;
  const parts = path.split("/");
  for (const part of parts) {
    if (part === "" || part === "." || part === "..") return null;
    if (/[\u0000-\u001f\u007f]/.test(part)) return null;
  }
  return parts.map((part) => encodeURIComponent(part)).join("/");
}

export function decodeUtf8(bytes: Uint8Array): string | null {
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  } catch {
    return null;
  }
}
