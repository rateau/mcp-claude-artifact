package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestStdioListsToolsAndReadsDesign(t *testing.T) {
	ResetClaudeAuthState()
	var calls []stdioHit
	var mu sync.Mutex
	canvas := `{"v":3,"title":"Onboarding","boards":{"project/Main.dc.html":{"x":0,"y":0,"w":390,"h":844}}}`
	artboard := "<!doctype html><html><body><h1>Onboarding</h1></body></html>\n"
	shell := "<!doctype html><html><body>editor shell</body></html>\n"
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	files := map[string]struct {
		contentType string
		body        []byte
		src         bool
	}{
		"project/canvas.json":  {contentType: "application/json", body: []byte(canvas)},
		"project/Main.dc.html": {contentType: "text/html", body: []byte(artboard)},
		"project/logo.png":     {contentType: "image/png", body: png},
		"index.html":           {contentType: "text/html", body: []byte(shell), src: true},
	}
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		calls = append(calls, stdioHit{
			origin: req.URL.Scheme + "://" + req.URL.Host,
			path:   req.URL.Path,
			via:    req.URL.Query().Get("via"),
			share:  req.URL.Query().Has("sk"),
			frame:  req.URL.Query().Has("__frame_t"),
			auth:   req.Header.Get("Authorization") != "",
			hash:   req.URL.Fragment != "",
		})
		mu.Unlock()
		if req.URL.Hostname() == "api.anthropic.com" {
			if req.Header.Get("Authorization") != "Bearer test-oauth-token" {
				return jsonResponse(401, `{"error":"unauthorized"}`), nil
			}
			manifest := make([]any, 0, len(files))
			for path, file := range files {
				item := map[string]any{
					"path": path, "contentType": file.contentType, "size": len(file.body), "sha256": shaBytes(file.body),
				}
				if file.src {
					item["src"] = map[string]any{"slug": "design-type", "ver": "1"}
				}
				manifest = append(manifest, item)
			}
			return jsonResponse(200, mustJSON(t, map[string]any{
				"ver": clientVersion, "title": "Onboarding", "assetToken": "test-asset-token",
				"mode": "owner", "fileCount": len(files), "files": manifest,
			})), nil
		}
		prefix := "/_f/" + clientVersion + "/_src/"
		if !strings.HasPrefix(req.URL.Path, prefix) {
			return jsonResponse(404, `{"error":"unexpected-content-path"}`), nil
		}
		path := strings.TrimPrefix(req.URL.Path, prefix)
		file, ok := files[path]
		if !ok {
			return jsonResponse(404, ""), nil
		}
		return bytesResponse(200, file.body, file.contentType), nil
	})
	session := startStdio(t, serverOptions{
		Load: LoadOptions{Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "test-oauth-token"}},
		HTTP: client,
	})
	defer session.close()

	initResult := session.call(t, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "0.0.0"},
	})
	if initResult["protocolVersion"] != "2025-06-18" {
		t.Fatal(initResult["protocolVersion"])
	}
	info, _ := initResult["serverInfo"].(map[string]any)
	if info["name"] != serverName || info["version"] != serverVersion {
		t.Fatal(info)
	}
	session.notify("notifications/initialized", nil)

	listed := session.call(t, "tools/list", map[string]any{})
	tools, _ := listed["tools"].([]any)
	names := make([]string, 0, len(tools))
	described := mustJSON(t, tools)
	for _, tool := range tools {
		item, _ := tool.(map[string]any)
		names = append(names, item["name"].(string))
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "list_artifact_files,read_artifact_file,read_artifact_sources" {
		t.Fatal(names)
	}
	for _, needle := range []string{"claude.ai/artifact", "claude.ai/code/artifact", "#artboard", `"offset"`, `"limit"`, `"paths"`, `"exclude"`} {
		if !strings.Contains(described, needle) {
			t.Fatal("missing", needle)
		}
	}

	shortText := session.tool(t, "list_artifact_files", map[string]any{
		"artifact": "https://claude.ai/artifact/" + clientShort + "?sk=" + clientShare + "#artboard-onboarding",
	})
	codeText := session.tool(t, "list_artifact_files", map[string]any{
		"artifact": "https://claude.ai/code/artifact/" + clientUUID + "#artboard-home",
	})
	if shortText.isError || codeText.isError {
		t.Fatal(shortText.text, codeText.text)
	}
	for _, needle := range []string{"project/canvas.json", "project/Main.dc.html"} {
		if !strings.Contains(shortText.text, needle) {
			t.Fatal(shortText.text)
		}
	}
	if !strings.Contains(codeText.text, "project/logo.png") {
		t.Fatal(codeText.text)
	}
	if strings.Contains(shortText.text, clientShare) || strings.Contains(shortText.text, "test-asset-token") || strings.Contains(shortText.text, "artboard") {
		t.Fatal(shortText.text)
	}
	one := session.tool(t, "read_artifact_file", map[string]any{
		"artifact": "https://claude.ai/artifact/" + clientShort + "#artboard-onboarding",
		"path":     "project/canvas.json",
	})
	if one.isError || !strings.Contains(one.text, "Onboarding") {
		t.Fatal(one)
	}
	sources := session.tool(t, "read_artifact_sources", map[string]any{
		"artifact": "https://claude.ai/code/artifact/" + clientUUID + "#artboard-ignored",
	})
	if sources.isError || !strings.Contains(sources.text, "<h1>Onboarding</h1>") {
		t.Fatal(sources.text)
	}
	if !strings.Contains(sources.text, `"reason": "binary"`) || !strings.Contains(sources.text, `"reason": "of_type"`) {
		t.Fatal(sources.text)
	}
	if strings.Contains(sources.text, "editor shell") {
		t.Fatal(sources.text)
	}
	binary := session.tool(t, "read_artifact_file", map[string]any{
		"artifact": "https://claude.ai/code/artifact/" + clientUUID,
		"path":     "project/logo.png",
	})
	if !binary.isError || !strings.Contains(binary.text, "binary asset") || !strings.Contains(binary.text, "not write the file") {
		t.Fatal(binary.text)
	}

	mu.Lock()
	defer mu.Unlock()
	var api, content []stdioHit
	for _, call := range calls {
		if call.origin == "https://api.anthropic.com" {
			api = append(api, call)
		}
		if strings.HasSuffix(call.origin, ".frame.claudeusercontent.com") {
			content = append(content, call)
		}
	}
	if len(api) < 2 || len(content) < 1 {
		t.Fatalf("api %d content %d", len(api), len(content))
	}
	for _, call := range api {
		if call.path != "/api/frame/"+clientUUID || call.via != "model_read" || !call.auth || call.hash || strings.Contains(call.path, "artboard") {
			t.Fatalf("%+v", call)
		}
	}
	if !api[0].share {
		t.Fatal("first call lost the share key")
	}
	absent := false
	for _, call := range api {
		if !call.share {
			absent = true
		}
	}
	if !absent {
		t.Fatal("expected a call without a share key")
	}
	for _, call := range content {
		if call.auth || !call.frame || call.hash || strings.Contains(call.path, "logo.png") {
			t.Fatalf("%+v", call)
		}
	}
}

func TestStdioForbiddenWritesNothing(t *testing.T) {
	ResetClaudeAuthState()
	var calls int
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		calls++
		if strings.HasSuffix(req.URL.Hostname(), "claudeusercontent.com") {
			t.Fatal("content host called")
		}
		return jsonResponse(403, `{"error":"forbidden"}`), nil
	})
	session := startStdio(t, serverOptions{
		Load: LoadOptions{Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "test-oauth-token"}},
		HTTP: client,
	})
	defer session.close()
	session.call(t, "initialize", map[string]any{"protocolVersion": "2024-11-05"})
	result := session.tool(t, "list_artifact_files", map[string]any{
		"artifact": "https://claude.ai/code/artifact/" + clientUUID + "#artboard-secret",
	})
	if !result.isError || !strings.Contains(result.text, "cannot open that artifact") || !strings.Contains(result.text, "HTTP 403") {
		t.Fatal(result.text)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestStdioMissingLoginDoesNotCallAPI(t *testing.T) {
	ResetClaudeAuthState()
	home := t.TempDir()
	calls := 0
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		calls++
		return jsonResponse(200, `{}`), nil
	})
	session := startStdio(t, serverOptions{
		Load: LoadOptions{
			Env: map[string]string{
				"CLAUDE_CODE_OAUTH_TOKEN": "",
				"HOME":                    home,
				"CLAUDE_CONFIG_DIR":       home,
			},
			Platform: "linux",
			Home:     home,
		},
		HTTP: client,
	})
	defer session.close()
	result := session.tool(t, "read_artifact_sources", map[string]any{
		"artifact": "https://claude.ai/artifact/" + clientShort + "#artboard-1",
	})
	if !result.isError || !strings.Contains(result.text, "No Claude login found") || !strings.Contains(result.text, "mcp-claude-artifact login") || !strings.Contains(result.text, "claude auth login") || !strings.Contains(result.text, "ANTHROPIC_API_KEY") {
		t.Fatal(result.text)
	}
	if calls != 0 {
		t.Fatal(calls)
	}
}

func TestStdioBinaryHandshake(t *testing.T) {
	bin := buildBinary(t)
	scratch := t.TempDir()
	home := t.TempDir()
	cmd := exec.Command(bin)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + home,
		"USERPROFILE=" + home,
		"CLAUDE_CONFIG_DIR=" + home,
		"TMPDIR=" + scratch,
		"TMP=" + scratch,
		"TEMP=" + scratch,
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stdin.Close()
		_ = cmd.Wait()
	}()
	reader := bufio.NewReader(stdout)
	writeLine(t, stdin, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "bin", "version": "0"}},
	})
	initLine := readLine(t, reader)
	if !strings.Contains(initLine, `"name":"claude-artifact"`) && !strings.Contains(initLine, `"name": "claude-artifact"`) {
		t.Fatal(initLine)
	}
	writeLine(t, stdin, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	writeLine(t, stdin, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	toolsLine := readLine(t, reader)
	for _, name := range []string{"list_artifact_files", "read_artifact_file", "read_artifact_sources"} {
		if !strings.Contains(toolsLine, name) {
			t.Fatal(toolsLine)
		}
	}
	writeLine(t, stdin, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "read_artifact_sources", "arguments": map[string]any{"artifact": "https://claude.ai/artifact/" + clientShort}},
	})
	loginLine := readLine(t, reader)
	if !strings.Contains(loginLine, "No Claude login found") || !strings.Contains(loginLine, "mcp-claude-artifact login") || !strings.Contains(loginLine, "ANTHROPIC_API_KEY") {
		t.Fatal(loginLine, stderr.String())
	}
	entries, err := os.ReadDir(scratch)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal(entries)
	}
}

type stdioHit struct {
	origin string
	path   string
	via    string
	share  bool
	frame  bool
	auth   bool
	hash   bool
}

type toolText struct {
	text    string
	isError bool
}

type stdioSession struct {
	in   io.WriteCloser
	out  *bufio.Reader
	done chan error
	id   int
}

func startStdio(t *testing.T, opts serverOptions) *stdioSession {
	t.Helper()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := runStdio(stdinR, stdoutW, opts)
		stdoutW.Close()
		done <- err
	}()
	return &stdioSession{in: stdinW, out: bufio.NewReader(stdoutR), done: done}
}

func (s *stdioSession) close() {
	s.in.Close()
	<-s.done
}

func (s *stdioSession) notify(method string, params any) {
	s.id++
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	raw, _ := json.Marshal(msg)
	s.in.Write(append(raw, '\n'))
}

func (s *stdioSession) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	s.id++
	msg := map[string]any{"jsonrpc": "2.0", "id": s.id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.in.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
	line, err := s.out.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Result map[string]any `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err, string(line))
	}
	if env.Error != nil {
		t.Fatal(env.Error.Message)
	}
	return env.Result
}

func (s *stdioSession) tool(t *testing.T, name string, args map[string]any) toolText {
	t.Helper()
	result := s.call(t, "tools/call", map[string]any{"name": name, "arguments": args})
	content, _ := result["content"].([]any)
	var text string
	for _, item := range content {
		entry, _ := item.(map[string]any)
		if entry["type"] == "text" {
			text += entry["text"].(string)
		}
	}
	isError, _ := result["isError"].(bool)
	return toolText{text: text, isError: isError}
}

func buildBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "mcp-claude-artifact")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func writeLine(t *testing.T, w io.Writer, msg any) {
	t.Helper()
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
}

func readLine(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func shaBytes(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
