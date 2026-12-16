package main

import (
	"errors"
	"strings"
	"testing"
)

const (
	refUUID  = "f4b247fd-1f87-45d4-aa06-1c6fc0a8dfaf"
	refShort = "XDY9dmBbcMBXqcRvYw8xJ2"
)

func TestParseArtifactRefForms(t *testing.T) {
	fromShort, err := ParseArtifactRef("https://claude.ai/artifact/" + refShort + "#artboard-onboarding")
	if err != nil {
		t.Fatal(err)
	}
	fromCode, err := ParseArtifactRef("https://claude.ai/code/artifact/" + strings.ToUpper(refUUID) + "/#artboard-home?unused=1")
	if err != nil {
		t.Fatal(err)
	}
	if fromShort.Slug != refUUID || fromCode.Slug != refUUID {
		t.Fatalf("slugs %s %s", fromShort.Slug, fromCode.Slug)
	}
	if fromShort.CanonicalURL != "https://claude.ai/code/artifact/"+refUUID || fromCode.CanonicalURL != fromShort.CanonicalURL {
		t.Fatalf("canonical %s %s", fromShort.CanonicalURL, fromCode.CanonicalURL)
	}
	if fromShort.ShareKey != "" {
		t.Fatal(fromShort.ShareKey)
	}
	if strings.Contains(mustJSON(t, fromShort), "artboard") || strings.Contains(mustJSON(t, fromCode), "unused") {
		t.Fatal("fragment or unused query leaked")
	}
}

func TestParseArtifactRefBareAndEmbedded(t *testing.T) {
	for _, input := range []string{refUUID, refShort, "https://www.claude.ai/artifact/" + refShort} {
		ref, err := ParseArtifactRef(input)
		if err != nil {
			t.Fatal(input, err)
		}
		if ref.Slug != refUUID {
			t.Fatal(input, ref.Slug)
		}
	}
	embedded, err := ParseArtifactRef("Implémente ce design https://claude.ai/artifact/" + refShort + "#artboard-1 dans le repo")
	if err != nil {
		t.Fatal(err)
	}
	if embedded.Slug != refUUID {
		t.Fatal(embedded.Slug)
	}
	bareHost, err := ParseArtifactRef("claude.ai/artifact/" + refShort)
	if err != nil || bareHost.Slug != refUUID {
		t.Fatal(bareHost, err)
	}
	quoted, err := ParseArtifactRef("<https://claude.ai/artifact/" + refShort + ">")
	if err != nil || quoted.Slug != refUUID {
		t.Fatal(quoted, err)
	}
}

func TestParseArtifactRefShareKey(t *testing.T) {
	ref, err := ParseArtifactRef("https://claude.ai/artifact/" + refShort + "?sk=abcdefghijklmnop#artboard-2")
	if err != nil {
		t.Fatal(err)
	}
	if ref.Slug != refUUID || ref.ShareKey != "abcdefghijklmnop" {
		t.Fatalf("%+v", ref)
	}
	if strings.Contains(ref.CanonicalURL, "sk=") || strings.Contains(ref.CanonicalURL, "artboard") {
		t.Fatal(ref.CanonicalURL)
	}
}

func TestParseArtifactRefRejections(t *testing.T) {
	mustArtifactCode(t, parseErr(t, "https://evil.example/artifact/"+refShort), errInvalidRef)
	err := parseErr(t, "http://claude.ai/artifact/"+refShort)
	if !strings.Contains(err.Error(), "https") {
		t.Fatal(err)
	}
	mustArtifactCode(t, parseErr(t, "https://user:pw@claude.ai/artifact/"+refShort), errInvalidRef)
	badKey := parseErr(t, "https://claude.ai/artifact/"+refShort+"?sk=short")
	if strings.Contains(badKey.Error(), "short") {
		t.Fatal(badKey)
	}
	several := parseErr(t, "https://claude.ai/artifact/"+refShort+" and https://claude.ai/code/artifact/"+refUUID)
	if !strings.Contains(several.Error(), "Several") {
		t.Fatal(several)
	}
	missing := parseErr(t, "   ")
	if !strings.Contains(missing.Error(), "Missing artifact link") {
		t.Fatal(missing)
	}
}

func TestParseArtifactRefBase58Vectors(t *testing.T) {
	zero, err := ParseArtifactRef("1111111111111111111111")
	if err != nil || zero.Slug != "00000000-0000-0000-0000-000000000000" {
		t.Fatal(zero, err)
	}
	max, err := ParseArtifactRef("YcVfxkQb6JRzqk5kF2tNLv")
	if err != nil || max.Slug != "ffffffff-ffff-ffff-ffff-ffffffffffff" {
		t.Fatal(max, err)
	}
	if _, err := ParseArtifactRef("zzzzzzzzzzzzzzzzzzzzzz"); err == nil {
		t.Fatal("expected overflow to fail")
	} else if !errors.As(err, new(*ArtifactError)) {
		t.Fatal(err)
	}
}

func parseErr(t *testing.T, input string) error {
	t.Helper()
	_, err := ParseArtifactRef(input)
	if err == nil {
		t.Fatal("expected error")
	}
	return err
}

func mustArtifactCode(t *testing.T, err error, code ErrorCode) {
	t.Helper()
	var ae *ArtifactError
	if !errors.As(err, &ae) {
		t.Fatalf("got %v", err)
	}
	if ae.Code != code {
		t.Fatalf("code %s (%s)", ae.Code, ae.Message)
	}
}
