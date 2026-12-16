package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

var runtimeRE = regexp.MustCompile(`<!-- frame-runtime -->[\s\S]*?<!-- /frame-runtime -->`)

const commentsTag = `<script type="application/json" id="__frame_comments__">`

// StripServedPage removes the host runtime and comments trailer from a served
// index.html when those markers are intact. Other files are returned unchanged.
func StripServedPage(html string) string {
	withoutRuntime := html
	if loc := runtimeRE.FindStringIndex(html); loc != nil {
		withoutRuntime = html[:loc[0]] + html[loc[1]:]
	}
	trimmed := strings.TrimRightFunc(withoutRuntime, unicode.IsSpace)
	start := strings.LastIndex(trimmed, commentsTag)
	if start == -1 || !strings.HasSuffix(trimmed, "</script>") {
		return withoutRuntime
	}
	payload := trimmed[start+len(commentsTag) : len(trimmed)-len("</script>")]
	var parsed any
	if err := json.Unmarshal([]byte(payload), &parsed); err != nil {
		return withoutRuntime
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return withoutRuntime
	}
	if _, ok := obj["mac"]; !ok {
		return withoutRuntime
	}
	head := trimmed[:start]
	if strings.HasSuffix(head, "\n") {
		return head[:len(head)-1]
	}
	return head
}
