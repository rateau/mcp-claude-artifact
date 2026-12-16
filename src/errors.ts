export type ArtifactErrorCode =
  | "auth"
  | "forbidden"
  | "invalid_ref"
  | "binary"
  | "too_large"
  | "protocol"
  | "network";

export class ArtifactError extends Error {
  readonly code: ArtifactErrorCode;

  constructor(code: ArtifactErrorCode, message: string) {
    super(message);
    this.name = "ArtifactError";
    this.code = code;
  }
}

/** Strip credentials that must never appear in a tool response or log line. */
const SECRET_JSON = /("(?:access_token|refresh_token|accessToken|refreshToken|assetToken)"\s*:\s*")[^"]*/gi;

/** Strips file tokens, share keys, and OAuth material from a message shown to the model. */
export function redactSecrets(value: string, secrets?: readonly string[]): string {
  let out = value
    .replace(/(__frame_t=)[^&\s'"]*/gi, "$1[redacted]")
    .replace(/([?&]sk=)[^&\s'"]*/gi, "$1[redacted]")
    .replace(/Bearer\s+\S+/gi, "Bearer [redacted]")
    .replace(SECRET_JSON, '$1[redacted]');
  if (secrets) {
    for (const secret of secrets) {
      if (secret.length >= 12) out = out.split(secret).join("[redacted]");
    }
  }
  return out;
}
