package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mcp-artifact-empty-config-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("XDG_CONFIG_HOME", dir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func TestPKCEVector(t *testing.T) {
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	if codeChallenge(verifier) != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Fatal(codeChallenge(verifier))
	}
	pair, err := newPKCE()
	if err != nil {
		t.Fatal(err)
	}
	if pair.State == pair.Verifier || pair.Challenge != codeChallenge(pair.Verifier) {
		t.Fatal("pkce pair was not derived")
	}
	if len(pair.Verifier) < 43 || len(pair.Verifier) > 128 || len(pair.State) < 43 {
		t.Fatalf("verifier %d state %d", len(pair.Verifier), len(pair.State))
	}
	for _, part := range []string{pair.Verifier, pair.State, pair.Challenge} {
		if strings.Trim(part, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			t.Fatal(part)
		}
	}
}

func TestAuthorizeURLParameters(t *testing.T) {
	raw := buildAuthorizeURL("http://localhost:43123/callback", "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", "state-value_1")
	if !strings.HasPrefix(raw, authorizeURL+"?code=true&client_id="+claudeCodeOAuthClientID+"&response_type=code&") {
		t.Fatal(raw)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	if q.Get("code") != "true" || q.Get("client_id") != claudeCodeOAuthClientID || q.Get("response_type") != "code" {
		t.Fatal(q)
	}
	if q.Get("redirect_uri") != "http://localhost:43123/callback" || q.Get("scope") != oauthLoginScope {
		t.Fatal(q)
	}
	if q.Get("code_challenge") != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" || q.Get("code_challenge_method") != "S256" || q.Get("state") != "state-value_1" {
		t.Fatal(q)
	}
}

func TestBrowserCommand(t *testing.T) {
	name, args := browserCommand("darwin", "https://claude.ai/oauth/authorize")
	if name != "open" || len(args) != 1 || args[0] != "https://claude.ai/oauth/authorize" {
		t.Fatal(name, args)
	}
	name, args = browserCommand("linux", "https://claude.ai/oauth/authorize")
	if name != "xdg-open" || len(args) != 1 {
		t.Fatal(name, args)
	}
	name, args = browserCommand("windows", "https://claude.ai/oauth/authorize")
	if name != "rundll32" || len(args) != 2 || args[0] != "url.dll,FileProtocolHandler" {
		t.Fatal(name, args)
	}
}

func TestCredentialsFromToken(t *testing.T) {
	creds, err := credentialsFromToken(map[string]any{
		"access_token":  "login-access-token-value",
		"refresh_token": "login-refresh-token-value",
		"expires_in":    json.Number("120"),
		"scope":         "user:profile user:inference",
	}, authNow)
	if err != nil {
		t.Fatal(err)
	}
	if creds.AccessToken != "login-access-token-value" || creds.RefreshToken != "login-refresh-token-value" {
		t.Fatal(creds)
	}
	if creds.ExpiresAt != authNow+120_000 {
		t.Fatal(creds.ExpiresAt)
	}
	if strings.Join(creds.Scopes, " ") != oauthLoginScope {
		t.Fatal(creds.Scopes)
	}
	fallback, err := credentialsFromToken(map[string]any{
		"access_token": "login-access-token-value",
		"scope":        "user:profile nope!",
	}, authNow)
	if err != nil {
		t.Fatal(err)
	}
	if fallback.ExpiresAt != authNow+defaultExpiresInSeconds*1000 || strings.Join(fallback.Scopes, " ") != oauthLoginScope {
		t.Fatal(fallback)
	}
	if _, err := credentialsFromToken(map[string]any{"refresh_token": "login-refresh-token-value"}, authNow); err == nil {
		t.Fatal("missing access token")
	}
}

func TestLoginExchangesCodeAndSavesCredentials(t *testing.T) {
	const (
		authCode     = "login-auth-code-value"
		accessToken  = "login-access-token-value"
		refreshToken = "login-refresh-token-value"
	)
	configHome := t.TempDir()
	var mu sync.Mutex
	var calls int
	var body []byte
	var header http.Header
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		mu.Lock()
		calls++
		body = append([]byte(nil), payload...)
		header = r.Header.Clone()
		mu.Unlock()
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"token_type":"Bearer","access_token":"`+accessToken+`","refresh_token":"`+refreshToken+`","expires_in":28800,"scope":"user:profile user:inference"}`)
	}))
	defer tokenServer.Close()

	var stdout, stderr bytes.Buffer
	err := runLogin(loginOptions{
		Load:     LoadOptions{ConfigHome: configHome, Now: nowPtr(authNow)},
		TokenURL: tokenServer.URL,
		Timeout:  3 * time.Second,
		Stdout:   &stdout,
		Stderr:   &stderr,
		Open: func(raw string) error {
			if !strings.Contains(stdout.String(), raw) {
				t.Fatal("authorize URL was not printed")
			}
			parsed, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			q := parsed.Query()
			if q.Get("code") != "true" || q.Get("scope") != oauthLoginScope || q.Get("code_challenge_method") != "S256" {
				t.Fatal(q)
			}
			redirect := q.Get("redirect_uri")
			if !strings.HasPrefix(redirect, "http://localhost:") || !strings.HasSuffix(redirect, "/callback") {
				t.Fatal(redirect)
			}
			resp := requestCallback(t, redirect, url.Values{"code": {authCode}, "state": {q.Get("state")}})
			page, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatal(resp.StatusCode, string(page))
			}
			if strings.Contains(string(page), authCode) || strings.Contains(string(page), accessToken) {
				t.Fatal("callback page leaked a credential")
			}
			return errors.New("browser missing")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatal(calls)
	}
	if header.Get("Authorization") != "" {
		t.Fatal("token exchange sent Authorization")
	}
	if header.Get("Content-Type") != "application/json" || header.Get("Accept") != "application/json" {
		t.Fatal(header)
	}
	if header.Get("Anthropic-Beta") != oauthBeta || header.Get("User-Agent") != userAgent {
		t.Fatal(header)
	}
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err, string(body))
	}
	if len(got) != 6 || got["grant_type"] != "authorization_code" || got["code"] != authCode || got["client_id"] != claudeCodeOAuthClientID {
		t.Fatalf("%s", body)
	}
	if got["state"] == "" || got["state"] == got["code_verifier"] {
		t.Fatalf("%s", body)
	}
	sum := sha256.Sum256([]byte(got["code_verifier"]))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	parsedOut, err := url.Parse(urlFromOutput(stdout.String()))
	if err != nil {
		t.Fatal(err)
	}
	if got["redirect_uri"] != parsedOut.Query().Get("redirect_uri") || got["state"] != parsedOut.Query().Get("state") {
		t.Fatalf("body %s url %s", body, parsedOut)
	}
	if parsedOut.Query().Get("code_challenge") != challenge || parsedOut.Query().Get("code_challenge_method") != "S256" {
		t.Fatal(parsedOut.RawQuery)
	}
	if strings.Contains(stdout.String(), accessToken) || strings.Contains(stdout.String(), refreshToken) || strings.Contains(stdout.String(), authCode) || strings.Contains(stdout.String(), got["code_verifier"]) {
		t.Fatal("login printed a credential")
	}
	if strings.Contains(stderr.String(), accessToken) || strings.Contains(stderr.String(), refreshToken) || strings.Contains(stderr.String(), authCode) || strings.Contains(stderr.String(), got["code_verifier"]) {
		t.Fatal(stderr.String())
	}
	if !strings.Contains(stderr.String(), "browser missing") {
		t.Fatal(stderr.String())
	}
	path := filepath.Join(configHome, appConfigFolder, "credentials.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %o", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %o", dirInfo.Mode().Perm())
	}
	savedRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(savedRaw), authCode) || strings.Contains(string(savedRaw), got["code_verifier"]) {
		t.Fatal("saved file kept the authorization code or verifier")
	}
	var saved oauthCredentialDocument
	if err := json.Unmarshal(savedRaw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.ClaudeAiOauth.AccessToken != accessToken || saved.ClaudeAiOauth.RefreshToken != refreshToken {
		t.Fatal(saved.ClaudeAiOauth)
	}
	if saved.ClaudeAiOauth.ExpiresAt != authNow+28_800_000 {
		t.Fatal(saved.ClaudeAiOauth.ExpiresAt)
	}
	if strings.Join(saved.ClaudeAiOauth.Scopes, " ") != oauthLoginScope {
		t.Fatal(saved.ClaudeAiOauth.Scopes)
	}
	loaded, err := LoadClaudeToken(LoadOptions{ConfigHome: configHome, Now: nowPtr(authNow), Platform: "linux"})
	if err != nil || loaded != accessToken {
		t.Fatal(loaded, err)
	}
}

func TestLoginRejectsStateMismatch(t *testing.T) {
	configHome := t.TempDir()
	calls := 0
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer tokenServer.Close()
	var stdout, stderr bytes.Buffer
	evil := strings.Repeat("z", 5000)
	err := runLogin(loginOptions{
		Load:     LoadOptions{ConfigHome: configHome, Now: nowPtr(authNow)},
		TokenURL: tokenServer.URL,
		Timeout:  3 * time.Second,
		Stdout:   &stdout,
		Stderr:   &stderr,
		Open: func(raw string) error {
			parsed, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			resp := requestCallback(t, parsed.Query().Get("redirect_uri"), url.Values{
				"code":  {"login-auth-code-value"},
				"state": {evil},
			})
			page, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatal(resp.StatusCode)
			}
			if strings.Contains(string(page), evil) || strings.Contains(string(page), "login-auth-code-value") {
				t.Fatal("callback page echoed the request")
			}
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "state mismatch") {
		t.Fatal(err)
	}
	if strings.Contains(err.Error(), evil) || strings.Contains(err.Error(), "login-auth-code-value") {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal(calls)
	}
	if _, statErr := os.Stat(filepath.Join(configHome, appConfigFolder, "credentials.json")); !os.IsNotExist(statErr) {
		t.Fatal(statErr)
	}
	combined := stdout.String() + stderr.String()
	if strings.Contains(combined, evil) || strings.Contains(combined, "login-auth-code-value") {
		t.Fatal(combined)
	}
}

func TestLoginRejectsProviderErrorAndMissingCode(t *testing.T) {
	configHome := t.TempDir()
	calls := 0
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer tokenServer.Close()
	for _, tc := range []struct {
		name  string
		query func(state string) url.Values
		want  string
	}{
		{
			name: "provider",
			query: func(state string) url.Values {
				return url.Values{"error": {"access_denied"}, "state": {state}}
			},
			want: "access_denied",
		},
		{
			name: "missing-code",
			query: func(state string) url.Values {
				return url.Values{"state": {state}}
			},
			want: "missing the authorization code",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runLogin(loginOptions{
				Load:     LoadOptions{ConfigHome: configHome},
				TokenURL: tokenServer.URL,
				Timeout:  3 * time.Second,
				Stdout:   io.Discard,
				Stderr:   io.Discard,
				Open: func(raw string) error {
					parsed, err := url.Parse(raw)
					if err != nil {
						t.Fatal(err)
					}
					resp := requestCallback(t, parsed.Query().Get("redirect_uri"), tc.query(parsed.Query().Get("state")))
					resp.Body.Close()
					if resp.StatusCode != http.StatusBadRequest {
						t.Fatal(resp.StatusCode)
					}
					return nil
				},
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatal(err)
			}
		})
	}
	if calls != 0 {
		t.Fatal(calls)
	}
}

func TestLoginRefusesTokenEndpoint(t *testing.T) {
	configHome := t.TempDir()
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"Invalid code"}`)
	}))
	defer tokenServer.Close()
	var stdout, stderr bytes.Buffer
	err := runLogin(loginOptions{
		Load:     LoadOptions{ConfigHome: configHome},
		TokenURL: tokenServer.URL,
		Timeout:  3 * time.Second,
		Stdout:   &stdout,
		Stderr:   &stderr,
		Open: func(raw string) error {
			parsed, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			resp := requestCallback(t, parsed.Query().Get("redirect_uri"), url.Values{
				"code":  {"login-auth-code-value"},
				"state": {parsed.Query().Get("state")},
			})
			resp.Body.Close()
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatal(err)
	}
	combined := stdout.String() + stderr.String() + err.Error()
	if strings.Contains(combined, "login-auth-code-value") {
		t.Fatal(combined)
	}
	if _, statErr := os.Stat(filepath.Join(configHome, appConfigFolder, "credentials.json")); !os.IsNotExist(statErr) {
		t.Fatal(statErr)
	}
}

func TestCredentialResolutionOrder(t *testing.T) {
	ResetClaudeAuthState()
	configHome := t.TempDir()
	claudeDir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  "file-access-token-value",
			"refreshToken": "file-refresh-token-value",
			"expiresAt":    authNow + 10*60_000,
			"scopes":       []string{"user:inference"},
		},
	})
	appPath := writeAppCredentials(t, configHome, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  "app-access-token-value",
			"refreshToken": "app-refresh-token-value",
			"expiresAt":    authNow + 10*60_000,
			"scopes":       []string{"user:profile", "user:inference"},
		},
	})
	before, err := os.ReadFile(appPath)
	if err != nil {
		t.Fatal(err)
	}
	session, err := ResolveClaudeSession(LoadOptions{
		Env:        map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "env-access-token-value", "CLAUDE_CONFIG_DIR": claudeDir},
		ConfigHome: configHome,
		Now:        nowPtr(authNow),
		ReadKeychain: func() (string, error) {
			t.Fatal("keychain should not be read when the env token is set")
			return "", nil
		},
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			t.Fatal("env token should not refresh")
			return nil, errors.New("refresh")
		}),
	})
	if err != nil || session.AccessToken != "env-access-token-value" || session.Refresh != nil {
		t.Fatal(session, err)
	}
	after, err := os.ReadFile(appPath)
	if err != nil || string(after) != string(before) {
		t.Fatal("app credentials changed", err)
	}

	ResetClaudeAuthState()
	session, err = ResolveClaudeSession(LoadOptions{
		Env:        map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
		ConfigHome: configHome,
		Platform:   "linux",
		Now:        nowPtr(authNow),
		ReadKeychain: func() (string, error) {
			t.Fatal("keychain should not be read when app credentials exist")
			return "", nil
		},
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			t.Fatal("valid app token should not refresh")
			return nil, errors.New("refresh")
		}),
	})
	if err != nil || session.AccessToken != "app-access-token-value" {
		t.Fatal(session, err)
	}
	text, code, err := statusText(LoadOptions{
		Env:        map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
		ConfigHome: configHome,
		Platform:   "linux",
		Now:        nowPtr(authNow),
	})
	if err != nil || code != 0 || !strings.Contains(text, "source: mcp-claude-artifact") || !strings.Contains(text, oauthLoginScope) {
		t.Fatal(code, err, text)
	}
	if strings.Contains(text, "app-access-token-value") || strings.Contains(text, "app-refresh-token-value") {
		t.Fatal(text)
	}

	ResetClaudeAuthState()
	emptyHome := t.TempDir()
	keychainHits := 0
	token, err := LoadClaudeToken(LoadOptions{
		Env:        map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
		ConfigHome: emptyHome,
		Platform:   "linux",
		Now:        nowPtr(authNow),
		ReadKeychain: func() (string, error) {
			keychainHits++
			return string(mustRaw(t, map[string]any{
				"claudeAiOauth": map[string]any{
					"accessToken": "keychain-access-token-value",
					"expiresAt":   authNow + 10*60_000,
				},
			})), nil
		},
	})
	if err != nil || token != "keychain-access-token-value" || keychainHits != 1 {
		t.Fatal(token, err, keychainHits)
	}
	fileToken, err := LoadClaudeToken(LoadOptions{
		Env:        map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
		ConfigHome: emptyHome,
		Platform:   "linux",
		Now:        nowPtr(authNow),
		ReadKeychain: func() (string, error) {
			return "", nil
		},
	})
	if err != nil || fileToken != "file-access-token-value" {
		t.Fatal(fileToken, err)
	}
}

func TestAppCredentialRefreshPersistsToAppFile(t *testing.T) {
	ResetClaudeAuthState()
	configHome := t.TempDir()
	claudeDir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  "file-access-token-value",
			"refreshToken": "file-refresh-token-value",
			"expiresAt":    authNow + 10*60_000,
		},
	})
	claudePath := filepath.Join(claudeDir, ".credentials.json")
	claudeBefore, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	appPath := writeAppCredentials(t, configHome, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  authOldAccess,
			"refreshToken": authOldRefresh,
			"expiresAt":    authNow - 60_000,
			"scopes":       []string{"user:profile", "user:inference"},
		},
	})
	var bodies [][]byte
	client := testHTTP(func(req *http.Request) (*http.Response, error) {
		payload, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, payload)
		return tokenResponse(), nil
	})
	session, err := ResolveClaudeSession(LoadOptions{
		Env:        map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
		ConfigHome: configHome,
		Platform:   "linux",
		Now:        nowPtr(authNow),
		HTTP:       client,
		ReadKeychain: func() (string, error) {
			t.Fatal("keychain should not be read")
			return "", nil
		},
		WriteKeychain: func(account, jsonText string) error {
			t.Fatal("keychain should not be written")
			return nil
		},
	})
	if err != nil || session.AccessToken != authNewAccess {
		t.Fatal(session, err)
	}
	if len(bodies) != 1 {
		t.Fatal(len(bodies))
	}
	var body struct {
		GrantType    string `json:"grant_type"`
		RefreshToken string `json:"refresh_token"`
		ClientID     string `json:"client_id"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(bodies[0], &body); err != nil {
		t.Fatal(err)
	}
	if body.GrantType != "refresh_token" || body.RefreshToken != authOldRefresh || body.ClientID != claudeCodeOAuthClientID || body.Scope != oauthLoginScope {
		t.Fatalf("%+v", body)
	}
	savedRaw, err := os.ReadFile(appPath)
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
	if saved.ClaudeAiOauth.AccessToken != authNewAccess || saved.ClaudeAiOauth.RefreshToken != authNewRefresh || saved.ClaudeAiOauth.ExpiresAt != authNow+28_800_000 {
		t.Fatal(saved.ClaudeAiOauth)
	}
	if strings.Join(saved.ClaudeAiOauth.Scopes, " ") != oauthLoginScope {
		t.Fatal(saved.ClaudeAiOauth.Scopes)
	}
	info, err := os.Stat(appPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	claudeAfter, err := os.ReadFile(claudePath)
	if err != nil || string(claudeAfter) != string(claudeBefore) {
		t.Fatal("Claude Code credentials changed", err)
	}
	if strings.Contains(string(savedRaw), authOldRefresh) || strings.Contains(string(claudeAfter), authNewAccess) {
		t.Fatal("tokens were written to the wrong store")
	}
}

func TestExpiredAppLoginDoesNotFallThrough(t *testing.T) {
	ResetClaudeAuthState()
	configHome := t.TempDir()
	claudeDir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  "file-access-token-value",
			"refreshToken": "file-refresh-token-value",
			"expiresAt":    authNow + 10*60_000,
		},
	})
	writeAppCredentials(t, configHome, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  authOldAccess,
			"refreshToken": authOldRefresh,
			"expiresAt":    authNow - 60_000,
		},
	})
	_, err := ResolveClaudeSession(LoadOptions{
		Env:        map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
		ConfigHome: configHome,
		Platform:   "linux",
		Now:        nowPtr(authNow),
		HTTP: testHTTP(func(req *http.Request) (*http.Response, error) {
			return jsonResponse(400, `{"error":"invalid_grant"}`), nil
		}),
	})
	mustArtifactCode(t, err, errAuth)
	if strings.Contains(err.Error(), "file-access-token-value") || strings.Contains(err.Error(), authOldRefresh) {
		t.Fatal(err)
	}
}

func TestLogoutRemovesOnlyAppCredentials(t *testing.T) {
	configHome := t.TempDir()
	claudeDir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": "file-access-token-value", "expiresAt": authNow + 10*60_000},
	})
	claudeBefore, err := os.ReadFile(filepath.Join(claudeDir, ".credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	appPath := writeAppCredentials(t, configHome, map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": "app-access-token-value", "expiresAt": authNow + 10*60_000},
	})
	var stdout bytes.Buffer
	if err := runLogout(loginOptions{Load: LoadOptions{ConfigHome: configHome}, Stdout: &stdout}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(appPath); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	claudeAfter, err := os.ReadFile(filepath.Join(claudeDir, ".credentials.json"))
	if err != nil || string(claudeAfter) != string(claudeBefore) {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), "app-access-token-value") {
		t.Fatal(stdout.String())
	}
	stdout.Reset()
	if err := runLogout(loginOptions{Load: LoadOptions{ConfigHome: configHome}, Stdout: &stdout}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "No mcp-claude-artifact login") {
		t.Fatal(stdout.String())
	}
}

func TestStatusDoesNotPrintTokens(t *testing.T) {
	configHome := t.TempDir()
	text, code, err := statusText(LoadOptions{
		Env:        map[string]string{"CLAUDE_CONFIG_DIR": t.TempDir()},
		ConfigHome: configHome,
		Platform:   "linux",
		Now:        nowPtr(authNow),
		ReadKeychain: func() (string, error) {
			return "", nil
		},
	})
	if err != nil || code != 1 || !strings.Contains(text, "mcp-claude-artifact login") || !strings.Contains(text, "claude auth login") {
		t.Fatal(code, err, text)
	}
	writeAppCredentials(t, configHome, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  "app-access-token-value",
			"refreshToken": "app-refresh-token-value",
			"expiresAt":    authNow - 1_000,
			"scopes":       []string{"user:inference"},
		},
	})
	text, code, err = statusText(LoadOptions{ConfigHome: configHome, Now: nowPtr(authNow), Platform: "linux"})
	if err != nil || code != 0 {
		t.Fatal(code, err, text)
	}
	if !strings.Contains(text, "expired") || !strings.Contains(text, "user:inference") || !strings.Contains(text, "mcp-claude-artifact") {
		t.Fatal(text)
	}
	if strings.Contains(text, "app-access-token-value") || strings.Contains(text, "app-refresh-token-value") {
		t.Fatal(text)
	}
	text, code, err = statusText(LoadOptions{
		Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "env-access-token-value"},
		Now: nowPtr(authNow),
	})
	if err != nil || code != 0 || !strings.Contains(text, "CLAUDE_CODE_OAUTH_TOKEN") || strings.Contains(text, "env-access-token-value") {
		t.Fatal(code, err, text)
	}
}

func TestCLICommands(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"nope"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "unknown command") {
		t.Fatal(code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "mcp-claude-artifact login") {
		t.Fatal(code, stdout.String())
	}
	stdout.Reset()
	if code := runCLI([]string{"login", "extra"}, &stdout, &stderr); code != 2 {
		t.Fatal(code, stderr.String())
	}
	home := t.TempDir()
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"status"}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "No Claude login found") {
		t.Fatal(code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), "sk-") {
		t.Fatal(stdout.String())
	}
}

func TestUnreadableAppCredentialsDoNotFallThrough(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file mode")
	}
	configHome := t.TempDir()
	claudeDir := homeWith(t, map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": "file-access-token-value", "expiresAt": authNow + 10*60_000},
	})
	path := writeAppCredentials(t, configHome, map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": "app-access-token-value", "expiresAt": authNow + 10*60_000},
	})
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	_, err := LoadClaudeToken(LoadOptions{
		Env:          map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
		ConfigHome:   configHome,
		Platform:     "linux",
		Now:          nowPtr(authNow),
		ReadKeychain: func() (string, error) { return "", nil },
	})
	mustArtifactCode(t, err, errAuth)
	if !strings.Contains(err.Error(), "mcp-claude-artifact login") || strings.Contains(err.Error(), "file-access-token-value") || strings.Contains(err.Error(), "app-access-token-value") {
		t.Fatal(err)
	}
}

func requestCallback(t *testing.T, redirect string, query url.Values) *http.Response {
	t.Helper()
	target := redirect
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	resp, err := http.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func urlFromOutput(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "https://") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func writeAppCredentials(t *testing.T, configHome string, cred any) string {
	t.Helper()
	dir := filepath.Join(configHome, appConfigFolder)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
