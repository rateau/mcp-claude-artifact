package main

import "testing"

func TestGuessContentType(t *testing.T) {
	if guessContentType("project/Main.dc.html", "application/octet-stream") != "text/html" {
		t.Fatal("generic artboard")
	}
	if guessContentType("project/Main.dc.html", "application/vnd.claude.design") != "text/html" {
		t.Fatal("unknown artboard")
	}
	if guessContentType("project/Main.dc.html", "text/html; charset=utf-8") != "text/html; charset=utf-8" {
		t.Fatal("explicit html")
	}
	if !isTextType(guessContentType("project/theme.css", "application/octet-stream")) {
		t.Fatal("css")
	}
	if guessContentType("project/logo.png", "application/octet-stream") != "image/png" {
		t.Fatal("generic png")
	}
	if guessContentType("project/logo.png", "image/png") != "image/png" {
		t.Fatal("png")
	}
	if isTextType(guessContentType("project/logo.png", "")) {
		t.Fatal("png is text")
	}
	quoted, ok := quoteRelativePath("project/my file.txt")
	if !ok || quoted != "project/my%20file.txt" {
		t.Fatal(quoted, ok)
	}
	if _, ok := quoteRelativePath("../secrets.env"); ok {
		t.Fatal("escaped path")
	}
	if _, ok := quoteRelativePath("project/%2e%2e/secret"); ok {
		t.Fatal("encoded path")
	}
}

func TestStripServedPage(t *testing.T) {
	source := "<!doctype html><html><body>shell</body></html>"
	served := source + "<!-- frame-runtime -->injected<!-- /frame-runtime -->\n" +
		`<script type="application/json" id="__frame_comments__">{"mac":"abc"}</script>`
	if StripServedPage(served) != source {
		t.Fatalf("%q", StripServedPage(served))
	}
	if StripServedPage(source) != source {
		t.Fatal("plain html changed")
	}
	kept := source + "<!-- frame-runtime -->injected<!-- /frame-runtime -->\n<script>nope</script>"
	if StripServedPage(kept) == source {
		t.Fatal("unrelated script was stripped")
	}
}
