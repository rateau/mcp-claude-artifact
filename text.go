package main

import (
	"strings"
	"unicode/utf8"
)

var textTypes = map[string]struct{}{
	"text/html":                 {},
	"text/css":                  {},
	"text/plain":                {},
	"text/markdown":             {},
	"text/csv":                  {},
	"text/javascript":           {},
	"application/javascript":    {},
	"application/json":          {},
	"application/manifest+json": {},
	"application/xml":           {},
	"text/xml":                  {},
	"image/svg+xml":             {},
}

var extensionTypes = map[string]string{
	".html":  "text/html",
	".css":   "text/css",
	".js":    "text/javascript",
	".mjs":   "text/javascript",
	".json":  "application/json",
	".txt":   "text/plain",
	".md":    "text/markdown",
	".csv":   "text/csv",
	".xml":   "application/xml",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".webp":  "image/webp",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".pdf":   "application/pdf",
}

func baseContentType(contentType string) string {
	part, _, _ := strings.Cut(contentType, ";")
	return strings.ToLower(strings.TrimSpace(part))
}

func isTextType(contentType string) bool {
	base := baseContentType(contentType)
	if base == "" {
		return false
	}
	if _, ok := textTypes[base]; ok || strings.HasPrefix(base, "text/") {
		return true
	}
	return strings.HasSuffix(base, "+json") || strings.HasSuffix(base, "+xml")
}

func guessContentType(path, declared string) string {
	fromExtension := extensionType(path)
	base := ""
	if declared != "" {
		base = baseContentType(declared)
	}
	// Design artboards are project/*.dc.html. A generic or unknown manifest type
	// must not hide them. An explicit image, font, audio, video, or PDF type wins.
	if fromExtension != "" && isGeneric(base) {
		return fromExtension
	}
	if fromExtension != "" && isTextType(fromExtension) && !isExplicitBinary(base) {
		if declared != "" && base != "" && isTextType(base) {
			return declared
		}
		return fromExtension
	}
	if declared != "" && base != "" {
		return declared
	}
	if fromExtension != "" {
		return fromExtension
	}
	return "application/octet-stream"
}

func extensionType(path string) string {
	slash := strings.LastIndex(path, "/")
	dot := strings.LastIndex(path, ".")
	if dot <= slash {
		return ""
	}
	return extensionTypes[strings.ToLower(path[dot:])]
}

func isGeneric(base string) bool {
	return base == "" || base == "application/octet-stream" || base == "binary/octet-stream"
}

func isExplicitBinary(base string) bool {
	if base == "" || isGeneric(base) || base == "image/svg+xml" {
		return false
	}
	if strings.HasPrefix(base, "text/") || strings.HasSuffix(base, "+xml") || strings.HasSuffix(base, "+json") {
		return false
	}
	if strings.HasPrefix(base, "image/") || strings.HasPrefix(base, "font/") || strings.HasPrefix(base, "audio/") || strings.HasPrefix(base, "video/") {
		return true
	}
	return base == "application/pdf" || base == "application/zip" || base == "application/gzip" || base == "application/wasm"
}

// quoteRelativePath returns a published path Claude can serve.
// The bool is false when the path could escape the artifact.
func quoteRelativePath(path string) (string, bool) {
	if path == "" || len(path) > 512 {
		return "", false
	}
	if strings.Contains(path, `\`) || strings.Contains(path, "%") {
		return "", false
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
		for _, r := range part {
			if r <= 0x1f || r == 0x7f {
				return "", false
			}
		}
	}
	encoded := make([]string, len(parts))
	for i, part := range parts {
		encoded[i] = encodeURIComponent(part)
	}
	return strings.Join(encoded, "/"), true
}

func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isURIUnescaped(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

func isURIUnescaped(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
		c == '-' || c == '_' || c == '.' || c == '!' || c == '~' || c == '*' || c == '\'' || c == '(' || c == ')'
}

func decodeUTF8(b []byte) (string, bool) {
	if !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}
