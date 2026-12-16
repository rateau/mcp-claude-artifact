package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestLineRoundTripAndPages(t *testing.T) {
	for _, sample := range []string{"", "a", "a\n", "a\nb", "a\nb\n", "a\n\nb\n", "\n", "\n\n"} {
		lines, trailing := splitLines(sample)
		if joinPage(lines, trailing) != sample {
			t.Fatalf("round trip %q", sample)
		}
		if countLines(sample) != len(lines) {
			t.Fatalf("count %q", sample)
		}
		page, err := paginateText("f.txt", sample, 1, 0)
		if err != nil {
			t.Fatal(sample, err)
		}
		if page.content != sample || page.hasMore {
			t.Fatalf("%q -> %+v", sample, page)
		}
	}

	page, err := paginateText("f.txt", "a\nb\nc\n", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if page.content != "b\n" || page.startLine != 2 || page.endLine != 2 || page.totalLines != 3 || !page.hasMore {
		t.Fatalf("%+v", page)
	}
	page, err = paginateText("f.txt", "a\nb", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if page.content != "a\n" || !page.hasMore || page.endLine != 1 || page.totalLines != 2 {
		t.Fatalf("%+v", page)
	}
	page, err = paginateText("f.txt", "a\nb", 2, 5)
	if err != nil {
		t.Fatal(err)
	}
	if page.content != "b" || page.hasMore || page.endLine != 2 {
		t.Fatalf("%+v", page)
	}

	_, err = paginateText("f.txt", "a\nb\n", 4, 1)
	mustArtifactCode(t, err, errInvalidRef)
	if !strings.Contains(err.Error(), "past the end") || !strings.Contains(err.Error(), "2 lines") {
		t.Fatal(err)
	}

	hugeLine := strings.Repeat("z", int(maxTextFileBytes)+1)
	_, err = paginateText("wide.txt", hugeLine, 1, 1)
	mustArtifactCode(t, err, errTooLarge)
	if !strings.Contains(err.Error(), "Line 1") || !strings.Contains(err.Error(), "not written to disk") {
		t.Fatal(err)
	}

	half := strings.Repeat("q", int(maxTextFileBytes)/2)
	wide := half + "\n" + half + "\n" + half + "\n"
	page, err = paginateText("wide.txt", wide, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !page.hasMore || page.endLine != 1 || page.totalLines != 3 || int64(len(page.content)) > maxTextFileBytes {
		t.Fatalf("%+v len %d", page, len(page.content))
	}
	if page.content != half+"\n" {
		t.Fatal("truncated page dropped a partial line or kept too much")
	}
}

func TestLargeFilePaginationInMemory(t *testing.T) {
	bundle := numberedBundle(20000, 80)
	if len(bundle) < 1_500_000 || len(bundle) > int(maxInMemoryBytes) {
		t.Fatalf("bundle is %d bytes", len(bundle))
	}
	oneLine := strings.Repeat("b", int(maxTextFileBytes)+80)
	var hits []string
	client := filesClient(t, map[string]memFile{
		"assets/app.css":   {body: bundle, kind: "text/css"},
		"assets/wide.js":   {body: oneLine, kind: "text/javascript"},
		"project/note.txt": {body: "one\ntwo\nthree\n", kind: "text/plain"},
	}, &hits)
	options := ClientOptions{Token: clientOAuth, HTTP: client}

	_, err := ReadArtifactFile(clientUUID, FileQuery{Path: "assets/app.css"}, options)
	mustArtifactCode(t, err, errTooLarge)
	if !strings.Contains(err.Error(), fmt.Sprintf("%d bytes", len(bundle))) || !strings.Contains(err.Error(), "20000 lines") || !strings.Contains(err.Error(), "offset") || !strings.Contains(err.Error(), "limit") || !strings.Contains(err.Error(), "not written to disk") {
		t.Fatal(err)
	}

	file, err := ReadArtifactFile(clientUUID, FileQuery{Path: "assets/app.css", Paginate: true, Offset: 1, Limit: 2}, options)
	if err != nil {
		t.Fatal(err)
	}
	if file.Size != int64(len(bundle)) || file.SHA256 != shaHex(bundle) || file.Content != firstLines(bundle, 2) {
		t.Fatalf("size %d sha %s content %q", file.Size, file.SHA256, file.Content)
	}
	if file.StartLine == nil || *file.StartLine != 1 || file.EndLine == nil || *file.EndLine != 2 || file.TotalLines == nil || *file.TotalLines != 20000 || file.HasMore == nil || !*file.HasMore {
		t.Fatalf("%+v", file)
	}
	if strings.Contains(file.Content, "L20000") {
		t.Fatal("page included the tail")
	}

	last, err := ReadArtifactFile(clientUUID, FileQuery{Path: "assets/app.css", Paginate: true, Offset: 19999, Limit: 10}, options)
	if err != nil {
		t.Fatal(err)
	}
	if last.HasMore == nil || *last.HasMore || last.EndLine == nil || *last.EndLine != 20000 || last.StartLine == nil || *last.StartLine != 19999 {
		t.Fatalf("%+v", last)
	}
	if !strings.Contains(last.Content, "L19999") || !strings.Contains(last.Content, "L20000") || strings.Contains(last.Content, "L19998") {
		t.Fatal(last.Content)
	}
	if int64(len(last.Content)) > maxTextFileBytes {
		t.Fatal(len(last.Content))
	}

	capped, err := ReadArtifactFile(clientUUID, FileQuery{Path: "assets/app.css", Paginate: true, Limit: 20000}, options)
	if err != nil {
		t.Fatal(err)
	}
	if capped.HasMore == nil || !*capped.HasMore || capped.EndLine == nil || *capped.EndLine >= 20000 || int64(len(capped.Content)) > maxTextFileBytes || capped.SHA256 != shaHex(bundle) {
		t.Fatalf("end %v hasMore %v len %d", capped.EndLine, capped.HasMore, len(capped.Content))
	}

	_, err = ReadArtifactFile(clientUUID, FileQuery{Path: "assets/app.css", Paginate: true, Offset: 20001, Limit: 1}, options)
	mustArtifactCode(t, err, errInvalidRef)
	if !strings.Contains(err.Error(), "past the end") {
		t.Fatal(err)
	}

	_, err = ReadArtifactFile(clientUUID, FileQuery{Path: "assets/wide.js", Paginate: true, Offset: 1, Limit: 1}, options)
	mustArtifactCode(t, err, errTooLarge)
	if !strings.Contains(err.Error(), "Line 1") || !strings.Contains(err.Error(), "not written to disk") {
		t.Fatal(err)
	}

	note, err := ReadArtifactFile(clientUUID, FileQuery{Path: "project/note.txt", Paginate: true, Offset: 2, Limit: 1}, options)
	if err != nil {
		t.Fatal(err)
	}
	if note.Content != "two\n" || note.StartLine == nil || *note.StartLine != 2 || note.HasMore == nil || !*note.HasMore || note.TotalLines == nil || *note.TotalLines != 3 {
		t.Fatalf("%+v %q", note, note.Content)
	}
	whole, err := ReadArtifactFile(clientUUID, FileQuery{Path: "project/note.txt"}, options)
	if err != nil {
		t.Fatal(err)
	}
	if whole.Content != "one\ntwo\nthree\n" || whole.StartLine != nil || whole.HasMore != nil {
		t.Fatalf("%+v", whole)
	}
}

func TestHashCheckedBeforePage(t *testing.T) {
	body := "hello\n"
	client := filesClient(t, map[string]memFile{
		"notes.txt": {body: body, kind: "text/plain", sha: strings.Repeat("ab", 32)},
	}, nil)
	_, err := ReadArtifactFile(clientUUID, FileQuery{Path: "notes.txt", Paginate: true, Offset: 1, Limit: 1}, ClientOptions{Token: clientOAuth, HTTP: client})
	mustArtifactCode(t, err, errProtocol)
	if !strings.Contains(err.Error(), "sha256") || strings.Contains(err.Error(), "hello") {
		t.Fatal(err)
	}
}

func TestMemoryCeilingSkipsDownloadAndStopsRead(t *testing.T) {
	var hits []string
	declared := int(maxInMemoryBytes) + 1
	client := filesClient(t, map[string]memFile{
		"giant.css": {body: "nope", kind: "text/css", size: declared, useSize: true},
	}, &hits)
	_, err := ReadArtifactFile(clientUUID, FileQuery{Path: "giant.css", Paginate: true, Offset: 1, Limit: 10}, ClientOptions{Token: clientOAuth, HTTP: client})
	mustArtifactCode(t, err, errTooLarge)
	if !strings.Contains(err.Error(), "in-memory") || !strings.Contains(err.Error(), "not written to disk") {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatal(hits)
	}
	sources, err := ReadArtifactSources(clientUUID, SourcesQuery{}, ClientOptions{Token: clientOAuth, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if reason(sources, "giant.css") != "too_large" || !strings.Contains(skipHint(sources, "giant.css"), "in-memory") || len(hits) != 0 {
		t.Fatal(sources.Skipped, hits)
	}

	stream := &countReader{max: int(maxInMemoryBytes) + 4096}
	streaming := testHTTP(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() == "api.anthropic.com" {
			return jsonResponse(200, mustJSON(t, map[string]any{
				"ver": clientVersion, "assetToken": clientAsset, "mode": "owner", "fileCount": 1,
				"files": []any{map[string]any{
					"path": "stream.css", "contentType": "text/css", "size": 10, "sha256": shaHex("x"),
				}},
			})), nil
		}
		return &http.Response{
			StatusCode:    200,
			Header:        make(http.Header),
			Body:          io.NopCloser(stream),
			ContentLength: int64(stream.max),
		}, nil
	})
	_, err = ReadArtifactFile(clientUUID, FileQuery{Path: "stream.css"}, ClientOptions{Token: clientOAuth, HTTP: streaming})
	mustArtifactCode(t, err, errTooLarge)
	if !strings.Contains(err.Error(), "in-memory") || !strings.Contains(err.Error(), "not written to disk") {
		t.Fatal(err)
	}
	if stream.n != int(maxInMemoryBytes)+1 {
		t.Fatalf("read %d bytes, ceiling %d", stream.n, maxInMemoryBytes)
	}
}

func TestSourceFiltersAndTooLargeHint(t *testing.T) {
	bundle := numberedBundle(20000, 80)
	var hits []string
	files := map[string]memFile{
		"project/canvas.json":      {body: "{\"v\":3}\n", kind: "application/json"},
		"project/Main.dc.html":     {body: "<h1>Welcome</h1>\n", kind: "text/html"},
		"project/sub/More.dc.html": {body: "<h1>More</h1>\n", kind: "text/html"},
		"assets/app.css":           {body: bundle, kind: "text/css"},
		"assets/extra.js":          {body: "console.log(1)\n", kind: "text/javascript"},
		"vendor/lib.js":            {body: "exports.lib = 1\n", kind: "text/javascript"},
		"project/logo.png":         {body: "PNG", kind: "image/png"},
		"index.html":               {body: "<p>shell</p>\n", kind: "text/html", ofType: true},
	}
	client := filesClient(t, files, &hits)
	options := ClientOptions{Token: clientOAuth, HTTP: client}

	selected, err := ReadArtifactSources(clientUUID, SourcesQuery{Paths: []string{"project/*.dc.html", "project/canvas.json"}}, options)
	if err != nil {
		t.Fatal(err)
	}
	if pathsOf(selected.Files) != "project/Main.dc.html,project/canvas.json" {
		t.Fatal(pathsOf(selected.Files), selected.Skipped)
	}
	if len(selected.Skipped) != 0 {
		t.Fatal(selected.Skipped)
	}
	if downloaded(hits, "assets/app.css") || downloaded(hits, "project/logo.png") || downloaded(hits, "project/sub/More.dc.html") {
		t.Fatal(hits)
	}

	hits = nil
	excluded, err := ReadArtifactSources(clientUUID, SourcesQuery{Exclude: []string{"assets/**", "vendor/**"}}, options)
	if err != nil {
		t.Fatal(err)
	}
	if pathsOf(excluded.Files) != "project/Main.dc.html,project/canvas.json,project/sub/More.dc.html" {
		t.Fatal(pathsOf(excluded.Files))
	}
	if reason(excluded, "project/logo.png") != "binary" || reason(excluded, "index.html") != "of_type" {
		t.Fatal(excluded.Skipped)
	}
	if reason(excluded, "assets/app.css") != "" || downloaded(hits, "assets/app.css") {
		t.Fatal(hits, excluded.Skipped)
	}

	hits = nil
	js, err := ReadArtifactSources(clientUUID, SourcesQuery{Paths: []string{"**/*.js"}, Exclude: []string{"vendor/**"}}, options)
	if err != nil {
		t.Fatal(err)
	}
	if pathsOf(js.Files) != "assets/extra.js" || len(js.Skipped) != 0 {
		t.Fatalf("%s %+v", pathsOf(js.Files), js.Skipped)
	}

	hits = nil
	onlyLarge, err := ReadArtifactSources(clientUUID, SourcesQuery{Paths: []string{"assets/app.css"}}, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyLarge.Files) != 0 || reason(onlyLarge, "assets/app.css") != "too_large" {
		t.Fatal(onlyLarge)
	}
	if hint := skipHint(onlyLarge, "assets/app.css"); !strings.Contains(hint, "read_artifact_file") || !strings.Contains(hint, "offset") || !strings.Contains(hint, "limit") {
		t.Fatal(hint)
	}
	if downloaded(hits, "assets/app.css") {
		t.Fatal("too_large file was downloaded")
	}

	shellSkipped, err := ReadArtifactSources(clientUUID, SourcesQuery{Paths: []string{"index.html"}}, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(shellSkipped.Files) != 0 || reason(shellSkipped, "index.html") != "of_type" {
		t.Fatal(shellSkipped)
	}
	shell, err := ReadArtifactSources(clientUUID, SourcesQuery{IncludeTypeFiles: true, Paths: []string{"index.html"}}, options)
	if err != nil {
		t.Fatal(err)
	}
	if pathsOf(shell.Files) != "index.html" || shell.Files[0].Content != "<p>shell</p>\n" || len(shell.Skipped) != 0 {
		t.Fatal(shell)
	}

	empty, err := ReadArtifactSources(clientUUID, SourcesQuery{Paths: []string{"missing/**"}}, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Files) != 0 || len(empty.Skipped) != 0 {
		t.Fatal(empty)
	}

	_, err = ReadArtifactSources(clientUUID, SourcesQuery{Exclude: []string{`vendor\lib.js`}}, options)
	mustArtifactCode(t, err, errInvalidRef)
	if !strings.Contains(err.Error(), "Invalid path pattern") {
		t.Fatal(err)
	}
}

func TestToolArgumentsPaginateAndFilter(t *testing.T) {
	ResetClaudeAuthState()
	bundle := numberedBundle(20000, 80)
	client := filesClient(t, map[string]memFile{
		"assets/app.css":      {body: bundle, kind: "text/css"},
		"project/canvas.json": {body: "{\"v\":1}\n", kind: "application/json"},
		"project/logo.png":    {body: "PNG", kind: "image/png"},
	}, nil)
	opts := serverOptions{
		Load: LoadOptions{Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": clientOAuth}},
		HTTP: client,
	}

	rejected := callTool(toolParams(t, "read_artifact_file", map[string]any{
		"artifact": clientUUID, "path": "assets/app.css", "offset": 0,
	}), serverOptions{HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
		t.Fatal("validation called the network")
		return nil, nil
	})})
	if !rejected.IsError || !strings.Contains(rejected.Content[0].Text, "offset") {
		t.Fatal(rejected.Content[0].Text)
	}
	badPaths := callTool(toolParams(t, "read_artifact_sources", map[string]any{
		"artifact": clientUUID, "paths": "assets/app.css",
	}), serverOptions{})
	if !badPaths.IsError || !strings.Contains(badPaths.Content[0].Text, "paths") {
		t.Fatal(badPaths.Content[0].Text)
	}
	badGlob := callTool(toolParams(t, "read_artifact_sources", map[string]any{
		"artifact": clientUUID, "exclude": []string{`..\secret`},
	}), serverOptions{})
	if !badGlob.IsError || !strings.Contains(badGlob.Content[0].Text, "Invalid path pattern") || strings.Contains(badGlob.Content[0].Text, "No Claude login") {
		t.Fatal(badGlob.Content[0].Text)
	}

	page := callTool(toolParams(t, "read_artifact_file", map[string]any{
		"artifact": clientUUID, "path": "assets/app.css", "offset": 1, "limit": 1,
	}), opts)
	if page.IsError {
		t.Fatal(page.Content[0].Text)
	}
	var parsed ArtifactReadFile
	if err := json.Unmarshal([]byte(page.Content[0].Text), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Content != firstLines(bundle, 1) || parsed.StartLine == nil || *parsed.StartLine != 1 || parsed.HasMore == nil || !*parsed.HasMore || parsed.TotalLines == nil || *parsed.TotalLines != 20000 || parsed.SHA256 != shaHex(bundle) {
		t.Fatalf("%+v", parsed)
	}

	filtered := callTool(toolParams(t, "read_artifact_sources", map[string]any{
		"artifact": clientUUID, "paths": []string{"project/canvas.json"}, "exclude": []string{"**/*.png"},
	}), opts)
	if filtered.IsError {
		t.Fatal(filtered.Content[0].Text)
	}
	if !strings.Contains(filtered.Content[0].Text, "project/canvas.json") || strings.Contains(filtered.Content[0].Text, "app.css") || strings.Contains(filtered.Content[0].Text, "logo.png") {
		t.Fatal(filtered.Content[0].Text)
	}
}

func TestPathGlobs(t *testing.T) {
	filter, err := newPathFilter(
		[]string{"project/canvas.json", "project/*.dc.html", "**/*.css", "vendor/**", "a/?/c.txt"},
		[]string{"**/*.png"},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"project/canvas.json", "project/Main.dc.html", "app.css", "assets/app.css", "vendor/lib.js", "vendor/a/b.js", "a/x/c.txt"} {
		if !filter.allows(path) {
			t.Fatal("want", path)
		}
	}
	for _, path := range []string{"project/canvasXjson", "project/sub/Main.dc.html", "logo.png", "dir/logo.png", "a/xy/c.txt", "other/lib.js"} {
		if filter.allows(path) {
			t.Fatal("unwanted", path)
		}
	}
	excluded, err := newPathFilter([]string{"**/*.js"}, []string{"vendor/**"})
	if err != nil {
		t.Fatal(err)
	}
	if !excluded.allows("assets/extra.js") || excluded.allows("vendor/lib.js") || excluded.allows("assets/app.css") {
		t.Fatal("exclude did not win")
	}
	open, err := newPathFilter(nil, nil)
	if err != nil || !open.allows("anywhere/file.txt") {
		t.Fatal(err)
	}
	if _, err := newPathFilter([]string{`bad\path`}, nil); err == nil {
		t.Fatal("backslash pattern accepted")
	}
}

type memFile struct {
	body    string
	kind    string
	ofType  bool
	sha     string
	size    int
	useSize bool
}

func filesClient(t *testing.T, files map[string]memFile, hits *[]string) *http.Client {
	t.Helper()
	return testHTTP(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() == "api.anthropic.com" {
			list := make([]any, 0, len(files))
			for path, file := range files {
				size := len(file.body)
				if file.useSize {
					size = file.size
				}
				sha := shaHex(file.body)
				if file.sha != "" {
					sha = file.sha
				}
				item := map[string]any{
					"path": path, "contentType": file.kind, "size": size, "sha256": sha,
				}
				if file.ofType {
					item["src"] = map[string]any{"slug": "t", "ver": "1"}
				}
				list = append(list, item)
			}
			return jsonResponse(200, mustJSON(t, map[string]any{
				"ver": clientVersion, "title": "Bundle", "assetToken": clientAsset,
				"mode": "owner", "fileCount": len(list), "files": list,
			})), nil
		}
		const prefix = "/_f/" + clientVersion + "/_src/"
		if !strings.HasPrefix(req.URL.Path, prefix) {
			t.Fatalf("path %s", req.URL.Path)
		}
		name := strings.TrimPrefix(req.URL.Path, prefix)
		if hits != nil {
			*hits = append(*hits, name)
		}
		file, ok := files[name]
		if !ok {
			return jsonResponse(404, ""), nil
		}
		return jsonResponse(200, file.body), nil
	})
}

func numberedBundle(lines, width int) string {
	var b strings.Builder
	b.Grow(lines * (width + 8))
	pad := strings.Repeat("a", width)
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&b, "L%05d %s\n", i, pad)
	}
	return b.String()
}

func firstLines(content string, n int) string {
	page, err := paginateText("f.txt", content, 1, n)
	if err != nil {
		panic(err)
	}
	return page.content
}

func pathsOf(files []ArtifactTextFile) string {
	names := make([]string, len(files))
	for i, file := range files {
		names[i] = file.Path
	}
	return strings.Join(names, ",")
}

func downloaded(hits []string, path string) bool {
	for _, hit := range hits {
		if hit == path {
			return true
		}
	}
	return false
}

func toolParams(t *testing.T, name string, args map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type countReader struct {
	n, max int
}

func (r *countReader) Read(p []byte) (int, error) {
	if r.n >= r.max {
		return 0, io.EOF
	}
	chunk := len(p)
	remain := r.max - r.n
	if chunk > remain {
		chunk = remain
	}
	for i := 0; i < chunk; i++ {
		p[i] = 'a'
	}
	r.n += chunk
	if r.n >= r.max {
		return chunk, io.EOF
	}
	return chunk, nil
}
