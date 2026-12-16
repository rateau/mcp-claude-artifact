package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const (
	clientUUID    = "f4b247fd-1f87-45d4-aa06-1c6fc0a8dfaf"
	clientShort   = "XDY9dmBbcMBXqcRvYw8xJ2"
	clientVersion = "1789541006-9f63"
	clientOAuth   = "oauth-test-token"
	clientAsset   = "asset-test-token"
	clientShare   = "abcdefghijklmnop"
)

func shaHex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

type mockFile struct {
	body        string
	contentType string
	ofType      bool
	served      string
}

func designFiles() map[string]mockFile {
	shellSource := "<!doctype html><html><body>shell</body></html>"
	return map[string]mockFile{
		"project/canvas.json": {body: "{\"v\":3,\"title\":\"Onboarding\"}\n", contentType: "application/json"},
		"project/Main.dc.html": {
			body:        "<!doctype html><html><body><h1>Welcome</h1></body></html>\n",
			contentType: "text/html",
		},
		"project/logo.png": {body: "PNG", contentType: "image/png"},
		"index.html": {
			body:        shellSource,
			contentType: "text/html",
			ofType:      true,
			served: shellSource + "<!-- frame-runtime -->injected<!-- /frame-runtime -->\n" +
				`<script type="application/json" id="__frame_comments__">{"mac":"abc"}</script>`,
		},
	}
}

type mockCall struct {
	url  string
	host string
	req  *http.Request
}

type installedMock struct {
	calls []mockCall
	http  *http.Client
}

func installMock(t *testing.T, options mockOptions) *installedMock {
	t.Helper()
	known := designFiles()
	mock := &installedMock{}
	mock.http = testHTTP(func(req *http.Request) (*http.Response, error) {
		mock.calls = append(mock.calls, mockCall{url: req.URL.String(), host: req.URL.Hostname(), req: req})
		if req.URL.Hostname() == "api.anthropic.com" {
			if options.status != 0 {
				return jsonResponse(options.status, `{"error":"no"}`), nil
			}
			files := make([]map[string]any, 0, len(known))
			for path, file := range known {
				item := map[string]any{
					"path":        path,
					"contentType": file.contentType,
					"size":        len(file.body),
					"sha256":      shaHex(file.body),
				}
				if file.ofType {
					item["src"] = map[string]any{"slug": "design-type", "ver": "1"}
				}
				files = append(files, item)
			}
			body := map[string]any{
				"ver":       clientVersion,
				"title":     "Onboarding",
				"mode":      "owner",
				"fileCount": len(files),
			}
			if !options.omitToken {
				body["assetToken"] = clientAsset
			}
			if !options.omitFiles {
				body["files"] = files
			}
			raw := mustJSON(t, body)
			return jsonResponse(200, raw), nil
		}
		if req.URL.Hostname() != clientUUID+".frame.claudeusercontent.com" {
			t.Fatalf("unexpected host %s", req.URL.Hostname())
		}
		if req.URL.Query().Get("__frame_t") != clientAsset {
			t.Fatalf("frame token %s", req.URL.Query().Get("__frame_t"))
		}
		prefix := "/_f/" + clientVersion + "/"
		if !strings.HasPrefix(req.URL.Path, prefix) {
			t.Fatalf("path %s", req.URL.Path)
		}
		path := strings.TrimPrefix(req.URL.Path, prefix)
		path = strings.TrimSuffix(path, "/")
		if path == "_files.json" {
			fileMap := map[string]any{}
			for filePath, file := range known {
				item := map[string]any{
					"contentType": file.contentType,
					"size":        len(file.body),
					"sha256":      shaHex(file.body),
				}
				if file.ofType {
					item["src"] = map[string]any{"slug": "design-type", "ver": "1"}
				}
				fileMap[filePath] = item
			}
			return jsonResponse(200, mustJSON(t, map[string]any{"ver": clientVersion, "files": fileMap})), nil
		}
		if strings.HasPrefix(path, "_src/") {
			if options.srcStatus != 0 {
				return jsonResponse(options.srcStatus, ""), nil
			}
			file, ok := known[path[len("_src/"):]]
			if !ok {
				return jsonResponse(404, ""), nil
			}
			return jsonResponse(200, file.body), nil
		}
		lookup := path
		if lookup == "" {
			lookup = "index.html"
		}
		file, ok := known[lookup]
		if !ok {
			return jsonResponse(404, ""), nil
		}
		served := file.body
		if file.served != "" {
			served = file.served
		}
		return jsonResponse(200, served), nil
	})
	return mock
}

type mockOptions struct {
	status    int
	omitFiles bool
	omitToken bool
	srcStatus int
}

func TestBothURLForms(t *testing.T) {
	mock := installMock(t, mockOptions{})
	listed, err := ListArtifactFiles("https://claude.ai/artifact/"+clientShort+"?sk="+clientShare+"#artboard-login", ClientOptions{
		Token: clientOAuth, HTTP: mock.http,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadArtifactFile("https://claude.ai/code/artifact/"+clientUUID+"#artboard-home", FileQuery{Path: "project/canvas.json"}, ClientOptions{
		Token: clientOAuth, HTTP: mock.http,
	}); err != nil {
		t.Fatal(err)
	}
	if listed.Slug != clientUUID || listed.Title != "Onboarding" {
		t.Fatalf("%+v", listed)
	}
	var sawArtboard, sawType bool
	for _, file := range listed.Files {
		if file.Path == "project/Main.dc.html" && file.Text && !file.OfType {
			sawArtboard = true
		}
		if file.Path == "index.html" && file.OfType {
			sawType = true
		}
	}
	if !sawArtboard || !sawType {
		t.Fatal(listed.Files)
	}
	encoded := mustJSON(t, listed)
	if strings.Contains(encoded, clientAsset) || strings.Contains(encoded, clientShare) || strings.Contains(encoded, "artboard") {
		t.Fatal(encoded)
	}
	var api, content []mockCall
	for _, call := range mock.calls {
		if call.host == "api.anthropic.com" {
			api = append(api, call)
		}
		if strings.HasSuffix(call.host, ".frame.claudeusercontent.com") {
			content = append(content, call)
		}
	}
	if len(api) < 1 || len(content) < 1 {
		t.Fatalf("api %d content %d", len(api), len(content))
	}
	for _, call := range api {
		if call.req.URL.Path != "/api/frame/"+clientUUID || call.req.URL.Query().Get("via") != "model_read" || call.req.URL.Fragment != "" {
			t.Fatal(call.url)
		}
		if strings.Contains(call.url, "artboard") {
			t.Fatal(call.url)
		}
		if call.req.Header.Get("Authorization") != "Bearer "+clientOAuth {
			t.Fatal(call.req.Header.Get("Authorization"))
		}
		if call.req.Header.Get("Anthropic-Beta") != "oauth-2025-04-20" {
			t.Fatal(call.req.Header.Get("Anthropic-Beta"))
		}
		if call.req.Header.Get("X-Frame-CP") != "go" || call.req.Header.Get("User-Agent") != userAgent {
			t.Fatal(call.req.Header)
		}
	}
	if api[0].req.URL.Query().Get("sk") != clientShare || api[1].req.URL.Query().Has("sk") {
		t.Fatal(api[0].url, api[1].url)
	}
	for _, call := range content {
		if call.req.Header.Get("Authorization") != "" || !call.req.URL.Query().Has("__frame_t") {
			t.Fatal(call.url, call.req.Header)
		}
		if strings.Contains(call.url, clientOAuth) || strings.Contains(call.url, "artboard") {
			t.Fatal(call.url)
		}
	}
}

func TestReadSourcesSkipsBinaryAndTypeFiles(t *testing.T) {
	mock := installMock(t, mockOptions{})
	sources, err := ReadArtifactSources("https://claude.ai/artifact/"+clientShort+"#artboard-1", SourcesQuery{}, ClientOptions{
		Token: clientOAuth, HTTP: mock.http,
	})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, file := range sources.Files {
		paths = append(paths, file.Path)
	}
	if strings.Join(paths, ",") != "project/Main.dc.html,project/canvas.json" {
		t.Fatal(paths)
	}
	for _, file := range sources.Files {
		if file.Path == "project/canvas.json" && file.Content != designFiles()["project/canvas.json"].body {
			t.Fatal(file.Content)
		}
		if file.Path == "project/Main.dc.html" && !strings.Contains(file.Content, "Welcome") {
			t.Fatal(file.Content)
		}
	}
	if reason(sources, "project/logo.png") != "binary" || reason(sources, "index.html") != "of_type" {
		t.Fatal(sources.Skipped)
	}
	for _, call := range mock.calls {
		if strings.Contains(call.req.URL.Path, "logo.png") {
			t.Fatal("downloaded a binary")
		}
	}
	if strings.Contains(mustJSON(t, sources), clientAsset) {
		t.Fatal("asset token leaked")
	}
}

func TestBinaryFileIsRefusedWithoutDownload(t *testing.T) {
	mock := installMock(t, mockOptions{})
	_, err := ReadArtifactFile("https://claude.ai/code/artifact/"+clientUUID, FileQuery{Path: "project/logo.png"}, ClientOptions{
		Token: clientOAuth, HTTP: mock.http,
	})
	mustArtifactCode(t, err, errBinary)
	if !strings.Contains(err.Error(), "not write the file") {
		t.Fatal(err)
	}
	for _, call := range mock.calls {
		if strings.HasSuffix(call.host, ".frame.claudeusercontent.com") {
			t.Fatal("content host was called")
		}
	}
}

func TestForbiddenDoesNotFetchBytes(t *testing.T) {
	mock := installMock(t, mockOptions{status: 403})
	_, err := ListArtifactFiles("https://claude.ai/artifact/"+clientShort, ClientOptions{Token: clientOAuth, HTTP: mock.http})
	mustArtifactCode(t, err, errForbidden)
	if !strings.Contains(err.Error(), "cannot open") {
		t.Fatal(err)
	}
	for _, call := range mock.calls {
		if call.host != "api.anthropic.com" {
			t.Fatal(call.host)
		}
	}
}

func TestUnauthorizedNamesAPIKey(t *testing.T) {
	mock := installMock(t, mockOptions{status: 401})
	_, err := ListArtifactFiles(clientUUID, ClientOptions{Token: clientOAuth, HTTP: mock.http})
	mustArtifactCode(t, err, errAuth)
	if !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Fatal(err)
	}
}

func TestSHA256Mismatch(t *testing.T) {
	mock := installMock(t, mockOptions{})
	original := mock.http.Transport.(roundTripFunc)
	mock.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := original(req)
		if err != nil || !strings.HasSuffix(req.URL.Path, "project/canvas.json") {
			return resp, err
		}
		canvas := designFiles()["project/canvas.json"].body
		return jsonResponse(200, strings.Replace(canvas, "Onboarding", "Onboardinx", 1)), nil
	})
	_, err := ReadArtifactFile(clientUUID, FileQuery{Path: "project/canvas.json"}, ClientOptions{Token: clientOAuth, HTTP: mock.http})
	mustArtifactCode(t, err, errProtocol)
	if !strings.Contains(err.Error(), "sha256") || strings.Contains(err.Error(), clientAsset) {
		t.Fatal(err)
	}
}

func TestMissingFilesLoadFromHost(t *testing.T) {
	mock := installMock(t, mockOptions{omitFiles: true})
	listed, err := ListArtifactFiles(clientUUID, ClientOptions{Token: clientOAuth, HTTP: mock.http})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Files) != 4 {
		t.Fatal(len(listed.Files))
	}
	saw := false
	for _, call := range mock.calls {
		if strings.HasSuffix(call.req.URL.Path, "/_files.json") {
			saw = true
		}
	}
	if !saw {
		t.Fatal("missing _files.json")
	}
}

func TestServedIndexHTMLStripsRuntime(t *testing.T) {
	mock := installMock(t, mockOptions{srcStatus: 404})
	file, err := ReadArtifactFile(clientUUID, FileQuery{Path: "index.html"}, ClientOptions{Token: clientOAuth, HTTP: mock.http})
	if err != nil {
		t.Fatal(err)
	}
	if file.Content != designFiles()["index.html"].body {
		t.Fatalf("%q", file.Content)
	}
}

func TestPathOutsideManifest(t *testing.T) {
	mock := installMock(t, mockOptions{})
	_, err := ReadArtifactFile(clientUUID, FileQuery{Path: "../secrets.env"}, ClientOptions{Token: clientOAuth, HTTP: mock.http})
	mustArtifactCode(t, err, errProtocol)
}

func TestUnauthorizedRefreshesOnce(t *testing.T) {
	var apiCalls int
	canvas := designFiles()["project/canvas.json"].body
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		apiCalls++
		if apiCalls == 1 {
			if req.Header.Get("Authorization") != "Bearer "+clientOAuth {
				t.Fatal(req.Header.Get("Authorization"))
			}
			return jsonResponse(401, "no"), nil
		}
		if req.Header.Get("Authorization") != "Bearer refreshed-access-token" {
			t.Fatal(req.Header.Get("Authorization"))
		}
		return jsonResponse(200, mustJSON(t, map[string]any{
			"ver":        clientVersion,
			"title":      "Onboarding",
			"assetToken": clientAsset,
			"mode":       "owner",
			"fileCount":  1,
			"files": []any{map[string]any{
				"path":        "project/canvas.json",
				"contentType": "application/json",
				"size":        len(canvas),
				"sha256":      shaHex(canvas),
			}},
		})), nil
	})
	refreshes := 0
	listing, err := ListArtifactFiles("https://claude.ai/artifact/"+clientShort+"?sk="+clientShare, ClientOptions{
		Token: clientOAuth,
		HTTP:  client,
		Refresh: func(context.Context) (string, error) {
			refreshes++
			return "refreshed-access-token", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshes != 1 || apiCalls != 2 || listing.Files[0].Path != "project/canvas.json" {
		t.Fatalf("refreshes %d calls %d listing %+v", refreshes, apiCalls, listing)
	}
	encoded := mustJSON(t, listing)
	if strings.Contains(encoded, clientShare) || strings.Contains(encoded, clientAsset) {
		t.Fatal(encoded)
	}
}

func TestGenericBinaryArtboardStaysText(t *testing.T) {
	artboard := designFiles()["project/Main.dc.html"].body
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(200, mustJSON(t, map[string]any{
			"ver":        clientVersion,
			"title":      "Onboarding",
			"assetToken": clientAsset,
			"mode":       "owner",
			"fileCount":  1,
			"files": []any{map[string]any{
				"path":        "project/Main.dc.html",
				"contentType": "application/octet-stream",
				"size":        len(artboard),
				"sha256":      shaHex(artboard),
			}},
		})), nil
	})
	listing, err := ListArtifactFiles("https://claude.ai/code/artifact/"+clientUUID, ClientOptions{Token: clientOAuth, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	file := listing.Files[0]
	if file.Path != "project/Main.dc.html" || file.ContentType != "text/html" || !file.Text || file.OfType {
		t.Fatalf("%+v", file)
	}
}

func TestNetworkErrorRedactsSecrets(t *testing.T) {
	_, err := ListArtifactFiles("https://claude.ai/artifact/"+clientShort+"?sk="+clientShare, ClientOptions{
		Token: clientOAuth,
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("connect failed https://api.anthropic.com/api/frame/" + clientUUID + "?via=model_read&sk=" + clientShare + " Bearer " + clientOAuth + " __frame_t=" + clientAsset)
		}),
	})
	mustArtifactCode(t, err, errNetwork)
	if strings.Contains(err.Error(), clientShare) || strings.Contains(err.Error(), clientOAuth) || strings.Contains(err.Error(), clientAsset) {
		t.Fatal(err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatal(err)
	}
}

func TestIncludeTypeFilesAndLimits(t *testing.T) {
	small := "ok"
	oversized := strings.Repeat("x", int(maxTextFileBytes)+1)
	allowHuge := false
	hugeDownloads := 0
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() != "api.anthropic.com" {
			if strings.Contains(req.URL.Path, "huge.txt") {
				if !allowHuge {
					t.Fatal("oversized file was downloaded during a bulk read")
				}
				hugeDownloads++
				return jsonResponse(200, oversized), nil
			}
			return jsonResponse(200, small), nil
		}
		return jsonResponse(200, mustJSON(t, map[string]any{
			"ver":        clientVersion,
			"assetToken": clientAsset,
			"mode":       "owner",
			"fileCount":  3,
			"files": []any{
				map[string]any{"path": "index.html", "contentType": "text/html", "size": len(small), "sha256": shaHex(small), "src": map[string]any{"slug": "t", "ver": "1"}},
				map[string]any{"path": "notes.txt", "contentType": "text/plain", "size": len(small), "sha256": shaHex(small)},
				map[string]any{"path": "huge.txt", "contentType": "text/plain", "size": len(oversized), "sha256": shaHex(oversized)},
			},
		})), nil
	})
	sources, err := ReadArtifactSources(clientUUID, SourcesQuery{}, ClientOptions{Token: clientOAuth, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources.Files) != 1 || sources.Files[0].Path != "notes.txt" || sources.Files[0].Content != small {
		t.Fatalf("%+v", sources.Files)
	}
	if reason(sources, "index.html") != "of_type" || reason(sources, "huge.txt") != "too_large" {
		t.Fatal(sources.Skipped)
	}
	if hint := skipHint(sources, "huge.txt"); !strings.Contains(hint, "read_artifact_file") || !strings.Contains(hint, "offset") || !strings.Contains(hint, "limit") {
		t.Fatal(hint)
	}
	withType, err := ReadArtifactSources(clientUUID, SourcesQuery{IncludeTypeFiles: true}, ClientOptions{Token: clientOAuth, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	sawShell := false
	for _, file := range withType.Files {
		if file.Path == "index.html" && file.Content == small {
			sawShell = true
		}
	}
	if !sawShell {
		t.Fatal(withType.Files)
	}
	allowHuge = true
	_, err = ReadArtifactFile(clientUUID, FileQuery{Path: "huge.txt"}, ClientOptions{Token: clientOAuth, HTTP: client})
	mustArtifactCode(t, err, errTooLarge)
	if !strings.Contains(err.Error(), "not written to disk") || !strings.Contains(err.Error(), "offset") || !strings.Contains(err.Error(), "limit") || !strings.Contains(err.Error(), "1 line") {
		t.Fatal(err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("%d bytes", len(oversized))) {
		t.Fatal(err)
	}
	if hugeDownloads != 1 {
		t.Fatalf("huge downloads %d", hugeDownloads)
	}
}

func TestTotalTextLimit(t *testing.T) {
	body := strings.Repeat("a", int(maxTextFileBytes))
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() != "api.anthropic.com" {
			return &http.Response{
				StatusCode:    200,
				Header:        make(http.Header),
				Body:          io.NopCloser(strings.NewReader(body)),
				ContentLength: int64(len(body)),
			}, nil
		}
		files := make([]any, 0, 5)
		for i := 0; i < 5; i++ {
			files = append(files, map[string]any{
				"path":        "f" + string(rune('a'+i)) + ".txt",
				"contentType": "text/plain",
				"size":        len(body),
				"sha256":      shaHex(body),
			})
		}
		return jsonResponse(200, mustJSON(t, map[string]any{
			"ver": clientVersion, "assetToken": clientAsset, "mode": "owner", "fileCount": 5, "files": files,
		})), nil
	})
	sources, err := ReadArtifactSources(clientUUID, SourcesQuery{}, ClientOptions{Token: clientOAuth, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources.Files) != 4 {
		t.Fatalf("got %d files", len(sources.Files))
	}
	if len(sources.Skipped) != 1 || sources.Skipped[0].Reason != "too_large" || !strings.Contains(sources.Skipped[0].Hint, "read_artifact_file") || !strings.Contains(sources.Skipped[0].Hint, "offset") || !strings.Contains(sources.Skipped[0].Hint, "paths") {
		t.Fatal(sources.Skipped)
	}
}

func reason(sources ArtifactSources, path string) string {
	for _, file := range sources.Skipped {
		if file.Path == path {
			return file.Reason
		}
	}
	return ""
}

func skipHint(sources ArtifactSources, path string) string {
	for _, file := range sources.Skipped {
		if file.Path == path {
			return file.Hint
		}
	}
	return ""
}
