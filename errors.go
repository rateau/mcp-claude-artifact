package main

import (
	"regexp"
	"strings"
)

// ErrorCode is the stable class of a failure returned to the model.
type ErrorCode string

const (
	errAuth       ErrorCode = "auth"
	errForbidden  ErrorCode = "forbidden"
	errInvalidRef ErrorCode = "invalid_ref"
	errBinary     ErrorCode = "binary"
	errTooLarge   ErrorCode = "too_large"
	errProtocol   ErrorCode = "protocol"
	errNetwork    ErrorCode = "network"
)

// ArtifactError is a failure the tool can show to the model.
type ArtifactError struct {
	Code    ErrorCode
	Message string
}

func (e *ArtifactError) Error() string { return e.Message }

func artifactError(code ErrorCode, message string) *ArtifactError {
	return &ArtifactError{Code: code, Message: message}
}

// Strip credentials that must never appear in a tool response or log line.
var (
	frameTokenRE = regexp.MustCompile(`(?i)(__frame_t=)[^&\s'"]*`)
	shareKeyRE   = regexp.MustCompile(`(?i)([?&]sk=)[^&\s'"]*`)
	bearerRE     = regexp.MustCompile(`(?i)Bearer\s+\S+`)
	secretJSONRE = regexp.MustCompile(`(?i)("(?:access_token|refresh_token|accessToken|refreshToken|assetToken)"\s*:\s*")[^"]*`)
)

// RedactSecrets strips file tokens, share keys, and OAuth material from a message shown to the model.
func RedactSecrets(value string, secrets []string) string {
	out := frameTokenRE.ReplaceAllString(value, "${1}[redacted]")
	out = shareKeyRE.ReplaceAllString(out, "${1}[redacted]")
	out = bearerRE.ReplaceAllString(out, "Bearer [redacted]")
	out = secretJSONRE.ReplaceAllString(out, "${1}[redacted]")
	for _, secret := range secrets {
		if len(secret) >= 12 {
			out = strings.ReplaceAll(out, secret, "[redacted]")
		}
	}
	return out
}
