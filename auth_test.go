package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	authToken      = "oauth-access-token-value"
	authClientID   = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	authNow        = int64(1_800_000_000_000)
	authOldAccess  = "old-access-token-value"
	authOldRefresh = "old-refresh-token-value"
	authNewAccess  = "new-access-token-value"
	authNewRefresh = "new-refresh-token-value"
)

func homeWith(t *testing.T, credentials any) string {
	t.Helper()
	dir := t.TempDir()
	var raw []byte
	switch value := credentials.(type) {
	case string:
		raw = []byte(value)
	default:
		var err error
		raw, err = json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func nowPtr(v int64) *int64 { return &v }

func TestLoadClaudeTokenFromEnv(t *testing.T) {
	token, err := LoadClaudeToken(LoadOptions{
		Env: map[string]string{
			"CLAUDE_CODE_OAUTH_TOKEN": authToken,
			"CLAUDE_CONFIG_DIR":       "/no/such/claude/config",
		},
		ReadKeychain: func() (string, error) {
			t.Fatal("keychain should not be read when the env token is set")
			return "", nil
		},
		Now: nowPtr(1_000),
	})
	if err != nil || token != authToken {
		t.Fatal(token, err)
	}
}

func TestLoadClaudeTokenPrefersClaudeAiOauth(t *testing.T) {
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  authToken,
			"refreshToken": "do-not-return",
			"expiresAt":    2_000,
		},
		"other": map[string]any{"accessToken": "wrong-token"},
	})
	token, err := LoadClaudeToken(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Now:          nowPtr(1_500),
		Platform:     "linux",
	})
	if err != nil || token != authToken {
		t.Fatal(token, err)
	}
}

func TestLoadClaudeTokenExpiryUnits(t *testing.T) {
	futureSeconds := time.Now().Unix() + 3600
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": authToken, "expiresAt": futureSeconds},
	})
	token, err := LoadClaudeToken(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
	})
	if err != nil || token != authToken {
		t.Fatal(token, err)
	}

	expired := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": authToken, "expiresAt": time.Now().UnixMilli() - 5_000},
	})
	_, err = LoadClaudeToken(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": expired},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
	})
	mustArtifactCode(t, err, errAuth)
	if !strings.Contains(err.Error(), "expired") || strings.Contains(err.Error(), authToken) {
		t.Fatal(err)
	}
}

func TestExpiredKeychainIsNotReplacedByFile(t *testing.T) {
	now := time.Now().UnixMilli()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": "file-token", "expiresAt": now + 60_000},
	})
	_, err := LoadClaudeToken(LoadOptions{
		Env: map[string]string{"CLAUDE_CONFIG_DIR": dir},
		Now: nowPtr(now),
		ReadKeychain: func() (string, error) {
			return string(mustRaw(t, map[string]any{
				"claudeAiOauth": map[string]any{"accessToken": "keychain-token", "expiresAt": now - 10_000},
			})), nil
		},
	})
	mustArtifactCode(t, err, errAuth)
	if !strings.Contains(err.Error(), "expired") || strings.Contains(err.Error(), "file-token") {
		t.Fatal(err)
	}
}

func TestMissingLogin(t *testing.T) {
	_, err := LoadClaudeToken(LoadOptions{
		Env: map[string]string{
			"CLAUDE_CONFIG_DIR":       "/no/such/claude/config",
			"CLAUDE_CODE_OAUTH_TOKEN": "  ",
			"ANTHROPIC_API_KEY":       "rejected-api-key",
		},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
	})
	mustArtifactCode(t, err, errAuth)
	if !strings.Contains(err.Error(), "mcp-claude-artifact login") || !strings.Contains(err.Error(), "claude auth login") || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") || !strings.Contains(err.Error(), "cookies") {
		t.Fatal(err)
	}
	if strings.Contains(err.Error(), "rejected-api-key") {
		t.Fatal(err)
	}
}

func TestWindowsMissingLogin(t *testing.T) {
	_, err := LoadClaudeToken(LoadOptions{
		Env:      map[string]string{},
		Home:     "C:/Users/dev",
		Platform: "win32",
	})
	mustArtifactCode(t, err, errAuth)
	if !strings.Contains(err.Error(), "USERPROFILE") || strings.Contains(err.Error(), "Keychain") {
		t.Fatal(err)
	}
	if !strings.Contains(err.Error(), `C:/Users/dev/.claude/.credentials.json`) && !strings.Contains(err.Error(), `C:\Users\dev\.claude\.credentials.json`) {
		t.Fatal(err)
	}
}

func TestKeychainAccountFromDump(t *testing.T) {
	dump := strings.Join([]string{
		`keychain: "/Users/dev/Library/Keychains/login.keychain-db"`,
		"attributes:",
		`"svce"<blob>="Claude Code-credentials"`,
		`"acct"<blob>="/Users/dev/.claude"`,
	}, "\n")
	if KeychainAccountFromDump(dump) != "/Users/dev/.claude" {
		t.Fatal(KeychainAccountFromDump(dump))
	}
	if KeychainAccountFromDump("no account here") != "" {
		t.Fatal("expected empty account")
	}
}

func tokenResponse() *http.Response {
	return jsonResponse(200, `{"access_token":"`+authNewAccess+`","refresh_token":"`+authNewRefresh+`","expires_in":28800}`)
}

func TestExpiredFileIsRefreshedBesideItself(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, `{
	  "claudeAiOauth": {
	    "accessToken": "`+authOldAccess+`",
	    "refreshToken": "`+authOldRefresh+`",
	    "expiresAt": `+itoa(authNow-60_000)+`,
	    "scopes": ["user:inference"]
	  }
	}`)
	var calls []httpRequestSnap
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		calls = append(calls, snapRequest(t, req))
		return tokenResponse(), nil
	})
	session, err := ResolveClaudeSession(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
		HTTP:         client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if session.AccessToken != authNewAccess || len(calls) != 1 {
		t.Fatalf("token %s calls %d", session.AccessToken, len(calls))
	}
	if calls[0].URL != "https://platform.claude.com/v1/oauth/token" || calls[0].Method != http.MethodPost {
		t.Fatal(calls[0])
	}
	if calls[0].Header.Get("Authorization") != "" {
		t.Fatal("refresh sent Authorization")
	}
	if calls[0].Header.Get("Content-Type") != "application/json" || calls[0].Header.Get("Accept") != "application/json" {
		t.Fatal(calls[0].Header)
	}
	if calls[0].Header.Get("Anthropic-Beta") != oauthBeta || calls[0].Header.Get("User-Agent") != userAgent {
		t.Fatal(calls[0].Header)
	}
	var body struct {
		GrantType    string `json:"grant_type"`
		RefreshToken string `json:"refresh_token"`
		ClientID     string `json:"client_id"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(calls[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.GrantType != "refresh_token" || body.RefreshToken != authOldRefresh || body.ClientID != authClientID || body.Scope != "user:inference" {
		t.Fatalf("%+v", body)
	}
	file := filepath.Join(dir, ".credentials.json")
	savedRaw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		ClaudeAiOauth struct {
			AccessToken  string   `json:"accessToken"`
			RefreshToken string   `json:"refreshToken"`
			ExpiresAt    int64    `json:"expiresAt"`
			Scopes       []string `json:"scopes"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(savedRaw, &saved); err != nil {
		t.Fatal(err, string(savedRaw))
	}
	if saved.ClaudeAiOauth.AccessToken != authNewAccess || saved.ClaudeAiOauth.RefreshToken != authNewRefresh {
		t.Fatalf("%+v", saved.ClaudeAiOauth)
	}
	if len(saved.ClaudeAiOauth.Scopes) != 1 || saved.ClaudeAiOauth.Scopes[0] != "user:inference" {
		t.Fatal(saved.ClaudeAiOauth.Scopes)
	}
	if saved.ClaudeAiOauth.ExpiresAt != authNow+28_800_000 {
		t.Fatal(saved.ClaudeAiOauth.ExpiresAt)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ".credentials.json" {
		t.Fatal(entries)
	}
	if strings.Contains(string(savedRaw), authOldRefresh) {
		t.Fatal("old refresh token was stored")
	}
}

func TestValidTokenIsNotRefreshed(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  authOldAccess,
			"refreshToken": authOldRefresh,
			"expiresAt":    authNow + 10*60_000,
		},
	})
	session, err := ResolveClaudeSession(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			t.Fatal("refresh should not run")
			return nil, errors.New("refresh")
		}),
	})
	if err != nil || session.AccessToken != authOldAccess {
		t.Fatal(session, err)
	}
}

func TestTokenInsideExpiryWindowRefreshesBeforeArtifactCall(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  authOldAccess,
			"refreshToken": authOldRefresh,
			"expiresAt":    authNow + 30_000,
		},
	})
	var seen []string
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		seen = append(seen, req.URL.String())
		if strings.HasPrefix(req.URL.String(), "https://platform.claude.com/") {
			return tokenResponse(), nil
		}
		if req.Header.Get("Authorization") != "Bearer "+authNewAccess {
			t.Fatalf("authorization %s", req.Header.Get("Authorization"))
		}
		if req.Body != nil {
			body, _ := io.ReadAll(req.Body)
			if strings.Contains(string(body), authOldRefresh) {
				t.Fatal("old refresh token leaked")
			}
		}
		if strings.Contains(req.URL.String(), authOldRefresh) {
			t.Fatal("old refresh token leaked")
		}
		return jsonResponse(200, `{
			"ver":"1789541006-9f63",
			"assetToken":"asset-test-token",
			"mode":"owner",
			"fileCount":1,
			"files":[{"path":"project/canvas.json","contentType":"application/json","size":2,"sha256":"`+strings.Repeat("ab", 32)+`"}]
		}`), nil
	})
	session, err := ResolveClaudeSession(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
		HTTP:         client,
	})
	if err != nil {
		t.Fatal(err)
	}
	listing, err := ListArtifactFiles("f4b247fd-1f87-45d4-aa06-1c6fc0a8dfaf", ClientOptions{Token: session.AccessToken, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if listing.Files[0].Path != "project/canvas.json" {
		t.Fatal(listing.Files[0].Path)
	}
	if seen[0] != "https://platform.claude.com/v1/oauth/token" {
		t.Fatal(seen)
	}
	tokenCalls := 0
	for _, url := range seen {
		if strings.Contains(url, "platform.claude.com") {
			tokenCalls++
		}
	}
	if tokenCalls != 1 {
		t.Fatal(seen)
	}
}

func TestEnvTokenIsNotRefreshed(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": authOldAccess, "refreshToken": authOldRefresh, "expiresAt": 1},
	})
	before, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	session, err := ResolveClaudeSession(LoadOptions{
		Env: map[string]string{
			"CLAUDE_CODE_OAUTH_TOKEN": "env-access-token-value",
			"CLAUDE_CONFIG_DIR":       dir,
		},
		ReadKeychain: func() (string, error) {
			t.Fatal("keychain should not be read")
			return "", nil
		},
		Now: nowPtr(authNow),
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			t.Fatal("refresh should not run")
			return nil, errors.New("refresh")
		}),
	})
	if err != nil || session.AccessToken != "env-access-token-value" || session.Refresh != nil {
		t.Fatal(session, err)
	}
	after, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if err != nil || string(after) != string(before) {
		t.Fatal(err)
	}
}

func TestExpiredKeychainIsRefreshedWithoutTouchingFile(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  "file-access-token-value",
			"refreshToken": "file-refresh-token-value",
			"expiresAt":    int64(9_000_000_000_000),
		},
	})
	var written, account string
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" {
			t.Fatal("authorization on refresh")
		}
		body, _ := io.ReadAll(req.Body)
		var payload struct {
			RefreshToken string `json:"refresh_token"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.RefreshToken != "keychain-refresh-token-value" {
			t.Fatal(payload.RefreshToken)
		}
		return jsonResponse(200, `{"access_token":"keychain-new-access-token","refresh_token":"keychain-new-refresh-token","expires_in":100}`), nil
	})
	session, err := ResolveClaudeSession(LoadOptions{
		Env:      map[string]string{"CLAUDE_CONFIG_DIR": dir},
		Platform: "darwin",
		Now:      nowPtr(authNow),
		ReadKeychain: func() (string, error) {
			return `{
				"claudeAiOauth": {
					"accessToken": "keychain-access-token-value",
					"refreshToken": "keychain-refresh-token-value",
					"expiresAt": ` + itoa(authNow-60_000) + `,
					"scopes": ["user:profile"]
				}
			}`, nil
		},
		WriteKeychain: func(itemAccount, jsonText string) error {
			account = itemAccount
			written = jsonText
			return nil
		},
		HTTP: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if session.AccessToken != "keychain-new-access-token" || account != dir {
		t.Fatalf("token %s account %s", session.AccessToken, account)
	}
	var saved struct {
		ClaudeAiOauth struct {
			AccessToken  string   `json:"accessToken"`
			RefreshToken string   `json:"refreshToken"`
			Scopes       []string `json:"scopes"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal([]byte(written), &saved); err != nil {
		t.Fatal(err, written)
	}
	if saved.ClaudeAiOauth.AccessToken != "keychain-new-access-token" || saved.ClaudeAiOauth.RefreshToken != "keychain-new-refresh-token" {
		t.Fatalf("%+v", saved.ClaudeAiOauth)
	}
	if len(saved.ClaudeAiOauth.Scopes) != 1 || saved.ClaudeAiOauth.Scopes[0] != "user:profile" {
		t.Fatal(saved.ClaudeAiOauth.Scopes)
	}
	if strings.Contains(written, "keychain-refresh-token-value") {
		t.Fatal("old keychain refresh stored")
	}
	var file struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.ClaudeAiOauth.AccessToken != "file-access-token-value" {
		t.Fatal(file.ClaudeAiOauth.AccessToken)
	}
}

func TestRefusedRefreshIsNotRetried(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken": authOldAccess, "refreshToken": authOldRefresh, "expiresAt": authNow - 60_000,
		},
	})
	var calls atomic.Int32
	_, err := ResolveClaudeSession(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return jsonResponse(400, `{"error":"invalid_grant","refresh_token":"`+authOldRefresh+`","access_token":"`+authOldAccess+`"}`), nil
		}),
	})
	mustArtifactCode(t, err, errAuth)
	if !strings.Contains(err.Error(), "invalid_grant") || strings.Contains(err.Error(), authOldRefresh) || strings.Contains(err.Error(), authOldAccess) {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	saved, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if err != nil || !strings.Contains(string(saved), authOldRefresh) {
		t.Fatal("credentials were overwritten", err)
	}
}

func TestInvalidGrantUsesNewerLogin(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken": authOldAccess, "refreshToken": authOldRefresh, "expiresAt": authNow - 60_000,
		},
	})
	session, err := ResolveClaudeSession(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			replacement := `{
				"claudeAiOauth": {
					"accessToken": "other-access-token-value",
					"refreshToken": "other-refresh-token-value",
					"expiresAt": 9000000000000
				}
			}`
			if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(replacement), 0o600); err != nil {
				t.Fatal(err)
			}
			return jsonResponse(400, `{"error":"invalid_grant","refresh_token":"`+authOldRefresh+`"}`), nil
		}),
	})
	if err != nil || session.AccessToken != "other-access-token-value" {
		t.Fatal(session, err)
	}
	var saved struct {
		ClaudeAiOauth struct {
			RefreshToken string `json:"refreshToken"`
		} `json:"claudeAiOauth"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.ClaudeAiOauth.RefreshToken != "other-refresh-token-value" {
		t.Fatal(saved.ClaudeAiOauth.RefreshToken)
	}
}

func TestRefreshNetworkFailureIsNotRetried(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken": authOldAccess, "refreshToken": authOldRefresh, "expiresAt": authNow - 60_000,
		},
	})
	var calls atomic.Int32
	_, err := ResolveClaudeSession(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, errors.New("socket hang up refresh_token=" + authOldRefresh)
		}),
	})
	mustArtifactCode(t, err, errNetwork)
	if strings.Contains(err.Error(), authOldRefresh) || !strings.Contains(err.Error(), "not retried") {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
}

func TestRefreshRedirectIsNotFollowed(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken": authOldAccess, "refreshToken": authOldRefresh, "expiresAt": authNow - 60_000,
		},
	})
	var calls atomic.Int32
	_, err := ResolveClaudeSession(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			header := make(http.Header)
			header.Set("Location", "https://evil.example/token")
			return &http.Response{StatusCode: 302, Header: header, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	})
	if err == nil || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
	if strings.Contains(err.Error(), authOldRefresh) || !strings.Contains(err.Error(), "not retried") {
		t.Fatal(err)
	}
}

func TestConcurrentRefreshesShareOneRequest(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken": authOldAccess, "refreshToken": authOldRefresh, "expiresAt": authNow - 60_000,
		},
	})
	release := make(chan struct{})
	var calls atomic.Int32
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		<-release
		return tokenResponse(), nil
	})
	opts := LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
		HTTP:         client,
	}
	var wg sync.WaitGroup
	var first, second ClaudeSession
	var err1, err2 error
	wg.Add(2)
	go func() {
		defer wg.Done()
		first, err1 = ResolveClaudeSession(opts)
	}()
	go func() {
		defer wg.Done()
		second, err2 = ResolveClaudeSession(opts)
	}()
	deadline := time.After(2 * time.Second)
	for calls.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("refresh did not start")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	time.Sleep(30 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("calls %d", calls.Load())
	}
	close(release)
	wg.Wait()
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if first.AccessToken != authNewAccess || second.AccessToken != authNewAccess || calls.Load() != 1 {
		t.Fatalf("%s %s calls %d", first.AccessToken, second.AccessToken, calls.Load())
	}
}

func TestExpiredRefreshToken(t *testing.T) {
	ResetClaudeAuthState()
	dir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":           authOldAccess,
			"refreshToken":          authOldRefresh,
			"expiresAt":             authNow - 60_000,
			"refreshTokenExpiresAt": authNow - 1,
		},
	})
	_, err := ResolveClaudeSession(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": dir},
		ReadKeychain: func() (string, error) { return "", nil },
		Platform:     "linux",
		Now:          nowPtr(authNow),
	})
	mustArtifactCode(t, err, errAuth)
	if !strings.Contains(err.Error(), "refresh token") || strings.Contains(err.Error(), authOldRefresh) {
		t.Fatal(err)
	}
}

type httpRequestSnap struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
}

func snapRequest(t *testing.T, req *http.Request) httpRequestSnap {
	t.Helper()
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	return httpRequestSnap{Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone(), Body: body}
}

func mustRaw(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
