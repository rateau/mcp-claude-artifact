package main

import (
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Bitcoin base58 alphabet. Claude's 22-character artifact ids use it for the UUID.
const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

var (
	uuidRE        = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	shareKeyREFmt = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	embeddedURLRE = regexp.MustCompile(`(?i)https://(?:www\.)?claude\.ai/(?:code/)?artifact/[A-Za-z0-9_-]+(?:\?[^\s#]*)?(?:#[^\s]*)?`)
	artifactPath  = regexp.MustCompile(`^/(?:code/)?artifact/([^/]+)/?$`)
)

// ArtifactRef is a parsed Claude artifact link.
type ArtifactRef struct {
	// Slug is the lowercase UUID used by the artifact API.
	Slug string
	// ShareKey is the ?sk= value when the pasted link has one. It is never a login token.
	ShareKey string
	// CanonicalURL is a stable link without a fragment or share key.
	CanonicalURL string
}

// ParseArtifactRef accepts a Claude artifact URL, a bare UUID, or a 22-character id.
func ParseArtifactRef(input string) (ArtifactRef, error) {
	raw := unwrapRef(input)
	if raw == "" {
		return ArtifactRef{}, artifactError(errInvalidRef, "Missing artifact link. Pass https://claude.ai/artifact/<id>, https://claude.ai/code/artifact/<uuid>, a UUID, or a 22-character id.")
	}
	if !hasWhitespace(raw) {
		if ref, ok, err := tryParseRef(raw); err != nil || ok {
			return ref, err
		}
	} else {
		matches := embeddedURLRE.FindAllString(raw, -1)
		seen := make(map[string]struct{}, len(matches))
		unique := make([]string, 0, len(matches))
		for _, match := range matches {
			if _, ok := seen[match]; ok {
				continue
			}
			seen[match] = struct{}{}
			unique = append(unique, match)
		}
		if len(unique) > 1 {
			return ArtifactRef{}, artifactError(errInvalidRef, "Several Claude artifact links were passed. Pass one link.")
		}
		if len(unique) == 1 {
			if ref, ok, err := tryParseRef(unique[0]); err != nil || ok {
				return ref, err
			}
		}
	}
	return ArtifactRef{}, artifactError(errInvalidRef, "Not a Claude artifact link or id. Pass https://claude.ai/artifact/<id> or https://claude.ai/code/artifact/<uuid>. A fragment such as #artboard-... is ignored and is not an id.")
}

func unwrapRef(input string) string {
	value := strings.TrimSpace(input)
	if len(value) >= 2 {
		first, last := value[0], value[len(value)-1]
		if (first == '<' && last == '>') || (first == '"' && last == '"') || (first == '\'' && last == '\'') || (first == '`' && last == '`') {
			value = strings.TrimSpace(value[1 : len(value)-1])
		}
	}
	return value
}

func hasWhitespace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func tryParseRef(value string) (ArtifactRef, bool, error) {
	if strings.Contains(value, "://") || strings.HasPrefix(value, "claude.ai/") || strings.HasPrefix(value, "www.claude.ai/") {
		raw := value
		if !strings.Contains(value, "://") {
			raw = "https://" + value
		}
		return parseArtifactURL(raw)
	}
	slug, ok := idToSlug(value)
	if !ok {
		return ArtifactRef{}, false, nil
	}
	return ArtifactRef{Slug: slug, CanonicalURL: canonicalArtifactURL(slug)}, true, nil
}

func parseArtifactURL(value string) (ArtifactRef, bool, error) {
	parsed, err := url.Parse(value)
	if err != nil {
		return ArtifactRef{}, false, nil
	}
	if parsed.User != nil {
		name := parsed.User.Username()
		pass, _ := parsed.User.Password()
		if name != "" || pass != "" {
			return ArtifactRef{}, false, artifactError(errInvalidRef, "The artifact link must not contain a username or password.")
		}
	}
	if parsed.Scheme != "https" {
		return ArtifactRef{}, false, artifactError(errInvalidRef, "The artifact link must be https://claude.ai/...")
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "claude.ai" && host != "www.claude.ai" {
		return ArtifactRef{}, false, artifactError(errInvalidRef, "The artifact link must be on claude.ai. Other hosts are refused so the Claude login is not sent elsewhere.")
	}
	match := artifactPath.FindStringSubmatch(parsed.Path)
	if len(match) < 2 || match[1] == "" {
		return ArtifactRef{}, false, nil
	}
	segment, err := url.PathUnescape(match[1])
	if err != nil {
		return ArtifactRef{}, false, nil
	}
	slug, ok := idToSlug(segment)
	if !ok {
		return ArtifactRef{}, false, nil
	}
	ref := ArtifactRef{Slug: slug, CanonicalURL: canonicalArtifactURL(slug)}
	share, err := readShareKey(parsed)
	if err != nil {
		return ArtifactRef{}, false, err
	}
	ref.ShareKey = share
	return ref, true, nil
}

func readShareKey(u *url.URL) (string, error) {
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", artifactError(errInvalidRef, "This artifact link has a share key (sk) that is not in the expected form. Copy the link again from Claude. The key is not repeated in this error.")
	}
	keys, ok := values["sk"]
	if !ok {
		return "", nil
	}
	key := ""
	if len(keys) > 0 {
		key = keys[0]
	}
	if !shareKeyREFmt.MatchString(key) {
		return "", artifactError(errInvalidRef, "This artifact link has a share key (sk) that is not in the expected form. Copy the link again from Claude. The key is not repeated in this error.")
	}
	return key, nil
}

func idToSlug(value string) (string, bool) {
	if uuidRE.MatchString(value) {
		return strings.ToLower(value), true
	}
	return decodeShortID(value)
}

func decodeShortID(value string) (string, bool) {
	if len(value) != 22 {
		return "", false
	}
	number := new(big.Int)
	base := big.NewInt(58)
	for _, character := range value {
		digit := strings.IndexRune(base58Alphabet, character)
		if digit < 0 {
			return "", false
		}
		number.Mul(number, base)
		number.Add(number, big.NewInt(int64(digit)))
	}
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	if number.Cmp(limit) >= 0 {
		return "", false
	}
	hex := number.Text(16)
	if len(hex) > 32 {
		return "", false
	}
	hex = strings.Repeat("0", 32-len(hex)) + hex
	return hex[0:8] + "-" + hex[8:12] + "-" + hex[12:16] + "-" + hex[16:20] + "-" + hex[20:], true
}

func canonicalArtifactURL(slug string) string {
	return "https://claude.ai/code/artifact/" + slug
}
