package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Browser sign-in for this tool. The authorization-code grant uses the same
// token endpoint and headers as the refresh grant in newRefreshRequest.
// platform.claude.com rejects the exchange unless code, redirect_uri,
// client_id, code_verifier, and state are all present.

const authorizeURL = "https://claude.ai/oauth/authorize"

const oauthLoginScope = "user:profile user:inference"

const appConfigFolder = "mcp-claude-artifact"

const loginTimeout = 5 * time.Minute

const cliUsage = `Usage:
  mcp-claude-artifact            run the stdio MCP server
  mcp-claude-artifact login      sign in to Claude in a browser
  mcp-claude-artifact logout     remove this tool's saved login
  mcp-claude-artifact status     show which login would be used
`

type loginOptions struct {
	Load     LoadOptions
	TokenURL string
	Open     func(string) error
	Stdout   io.Writer
	Stderr   io.Writer
	Timeout  time.Duration
}

type pkcePair struct {
	Verifier  string
	Challenge string
	State     string
}

type oauthCodeBody struct {
	GrantType    string `json:"grant_type"`
	Code         string `json:"code"`
	RedirectURI  string `json:"redirect_uri"`
	ClientID     string `json:"client_id"`
	CodeVerifier string `json:"code_verifier"`
	State        string `json:"state"`
}

type oauthCredentials struct {
	AccessToken           string   `json:"accessToken"`
	RefreshToken          string   `json:"refreshToken,omitempty"`
	ExpiresAt             int64    `json:"expiresAt"`
	Scopes                []string `json:"scopes"`
	RefreshTokenExpiresAt int64    `json:"refreshTokenExpiresAt,omitempty"`
}

type oauthCredentialDocument struct {
	ClaudeAiOauth oauthCredentials `json:"claudeAiOauth"`
}

type callbackOutcome struct {
	code string
	err  error
}

type loopbackCallback struct {
	redirect string
	server   *http.Server
	result   chan callbackOutcome
	expected []byte
	stop     sync.Once
	finish   sync.Once
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "mcp-claude-artifact: missing command")
		fmt.Fprint(stderr, cliUsage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		if len(args) != 1 {
			fmt.Fprint(stderr, cliUsage)
			return 2
		}
		fmt.Fprint(stdout, cliUsage)
		return 0
	case "login", "logout", "status":
		if len(args) != 1 {
			fmt.Fprintf(stderr, "mcp-claude-artifact: %s does not take arguments\n", args[0])
			fmt.Fprint(stderr, cliUsage)
			return 2
		}
	default:
		fmt.Fprintf(stderr, "mcp-claude-artifact: unknown command %q\n", args[0])
		fmt.Fprint(stderr, cliUsage)
		return 2
	}
	opts := loginOptions{Stdout: stdout, Stderr: stderr}
	switch args[0] {
	case "login":
		if err := runLogin(opts); err != nil {
			fmt.Fprintf(stderr, "mcp-claude-artifact: %s\n", err)
			return 1
		}
		return 0
	case "logout":
		if err := runLogout(opts); err != nil {
			fmt.Fprintf(stderr, "mcp-claude-artifact: %s\n", err)
			return 1
		}
		return 0
	default:
		code, err := runStatus(opts)
		if err != nil {
			fmt.Fprintf(stderr, "mcp-claude-artifact: %s\n", err)
			return 1
		}
		return code
	}
}

func runLogin(opts loginOptions) error {
	pair, err := newPKCE()
	if err != nil {
		return err
	}
	callback, err := startCallback(pair.State)
	if err != nil {
		return err
	}
	defer callback.shutdown()
	authURL := buildAuthorizeURL(callback.redirect, pair.Challenge, pair.State)
	fmt.Fprintf(opts.stdout(), "Sign in to Claude in your browser.\nIf the browser does not open, use this URL:\n%s\n", authURL)
	open := opts.Open
	if open == nil {
		open = openBrowser
	}
	if err := open(authURL); err != nil {
		fmt.Fprintf(opts.stderr(), "Could not open a browser (%s).\nOpen the URL above to sign in.\n", err)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = loginTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var outcome callbackOutcome
	select {
	case outcome = <-callback.result:
	case <-timer.C:
		return errors.New("timed out waiting for Claude sign-in")
	}
	if outcome.err != nil {
		return outcome.err
	}
	creds, err := exchangeAuthorizationCode(opts.Load.HTTP, opts.TokenURL, oauthCodeBody{
		GrantType:    "authorization_code",
		Code:         outcome.code,
		RedirectURI:  callback.redirect,
		ClientID:     claudeCodeOAuthClientID,
		CodeVerifier: pair.Verifier,
		State:        pair.State,
	}, opts.Load.now())
	if err != nil {
		return err
	}
	path, err := appCredentialsFile(opts.Load)
	if err != nil {
		return err
	}
	if err := saveAppCredentials(path, creds); err != nil {
		return fmt.Errorf("could not save the Claude login: %w", err)
	}
	fmt.Fprintf(opts.stdout(), "Signed in. Saved credentials to %s.\n", path)
	return nil
}

func runLogout(opts loginOptions) error {
	path, err := appCredentialsFile(opts.Load)
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		fmt.Fprintln(opts.stdout(), "No mcp-claude-artifact login is saved.")
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(opts.stdout(), "Removed the mcp-claude-artifact login. Claude Code credentials were not changed.")
	return nil
}

func runStatus(opts loginOptions) (int, error) {
	text, code, err := statusText(opts.Load)
	if err != nil {
		return 1, err
	}
	fmt.Fprint(opts.stdout(), text)
	return code, nil
}

func statusText(options LoadOptions) (string, int, error) {
	login, err := readLogin(options)
	if err != nil {
		var ae *ArtifactError
		if errors.As(err, &ae) && strings.HasPrefix(ae.Message, "No Claude login found") {
			return ae.Message + "\n", 1, nil
		}
		return "", 1, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "signed in\nsource: %s\n", loginSourceLabel(login))
	if scope := storedScope(login); scope != "" {
		fmt.Fprintf(&b, "scopes: %s\n", scope)
	}
	if login.hasExpiry {
		when := time.UnixMilli(login.expiresAt).UTC().Format(time.RFC3339)
		state := "valid"
		if login.expiresAt <= options.now() {
			state = "expired"
		}
		fmt.Fprintf(&b, "expires: %s (%s)\n", when, state)
	}
	text := b.String()
	if credentialLeaked(text, login.accessToken) || (login.hasRefresh && credentialLeaked(text, login.refreshToken)) {
		return "", 1, errors.New("refusing to print a credential")
	}
	return text, 0, nil
}

func credentialLeaked(text, secret string) bool {
	return len(secret) >= 12 && strings.Contains(text, secret)
}

func loginSourceLabel(login storedLogin) string {
	switch login.source {
	case "env":
		return "CLAUDE_CODE_OAUTH_TOKEN"
	case "app":
		return "mcp-claude-artifact"
	case "keychain":
		return "Claude Code keychain"
	case "file":
		return "Claude Code credentials"
	default:
		if login.source == "" {
			return "unknown"
		}
		return login.source
	}
}

func (o loginOptions) stdout() io.Writer {
	if o.Stdout != nil {
		return o.Stdout
	}
	return os.Stdout
}

func (o loginOptions) stderr() io.Writer {
	if o.Stderr != nil {
		return o.Stderr
	}
	return os.Stderr
}

func newPKCE() (pkcePair, error) {
	verifier, err := randomToken(32)
	if err != nil {
		return pkcePair{}, err
	}
	state, err := randomToken(32)
	if err != nil {
		return pkcePair{}, err
	}
	return pkcePair{Verifier: verifier, Challenge: codeChallenge(verifier), State: state}, nil
}

func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func codeChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func buildAuthorizeURL(redirectURI, challenge, state string) string {
	pairs := [][2]string{
		{"code", "true"},
		{"client_id", claudeCodeOAuthClientID},
		{"response_type", "code"},
		{"redirect_uri", redirectURI},
		{"scope", oauthLoginScope},
		{"code_challenge", challenge},
		{"code_challenge_method", "S256"},
		{"state", state},
	}
	var b strings.Builder
	b.WriteString(authorizeURL)
	b.WriteByte('?')
	for i, pair := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(pair[0]))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(pair[1]))
	}
	return b.String()
}

func startCallback(expectedState string) (*loopbackCallback, error) {
	v4, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := v4.Addr().(*net.TCPAddr).Port
	v6, v6err := net.Listen("tcp", net.JoinHostPort("::1", strconv.Itoa(port)))
	if v6err != nil {
		v6 = nil
	}
	cb := &loopbackCallback{
		redirect: fmt.Sprintf("http://localhost:%d/callback", port),
		result:   make(chan callbackOutcome, 1),
		expected: []byte(expectedState),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", cb.serveHTTP)
	cb.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       5 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	cb.server.SetKeepAlivesEnabled(false)
	go func() { _ = cb.server.Serve(v4) }()
	if v6 != nil {
		go func() { _ = cb.server.Serve(v6) }()
	}
	if err := waitListening(net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err != nil {
		cb.shutdown()
		return nil, err
	}
	if v6 != nil {
		if err := waitListening(net.JoinHostPort("::1", strconv.Itoa(port))); err != nil {
			cb.shutdown()
			return nil, err
		}
	}
	return cb, nil
}

func waitListening(addr string) error {
	deadline := time.Now().Add(2 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil
		}
		last = err
		time.Sleep(5 * time.Millisecond)
	}
	if last == nil {
		last = errors.New("callback server did not start")
	}
	return last
}

func (c *loopbackCallback) shutdown() {
	c.stop.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = c.server.Shutdown(ctx)
	})
}

func (c *loopbackCallback) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/callback" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeCallback(w, http.StatusMethodNotAllowed, callbackBadPage)
		return
	}
	query := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), c.expected) != 1 {
		writeCallback(w, http.StatusBadRequest, callbackBadPage)
		c.complete(callbackOutcome{err: errors.New("OAuth state mismatch")})
		return
	}
	if providerErr := query.Get("error"); providerErr != "" {
		writeCallback(w, http.StatusBadRequest, callbackBadPage)
		c.complete(callbackOutcome{err: providerSigninError(providerErr)})
		return
	}
	code := query.Get("code")
	if code == "" || len(code) > 2048 {
		writeCallback(w, http.StatusBadRequest, callbackBadPage)
		c.complete(callbackOutcome{err: errors.New("OAuth callback was missing the authorization code")})
		return
	}
	writeCallback(w, http.StatusOK, callbackOKPage)
	c.complete(callbackOutcome{code: code})
}

func (c *loopbackCallback) complete(outcome callbackOutcome) {
	c.finish.Do(func() {
		c.result <- outcome
	})
}

func providerSigninError(code string) error {
	if oauthCodeRE.MatchString(code) && len(code) <= 64 {
		return fmt.Errorf("Claude sign-in failed (%s)", code)
	}
	return errors.New("Claude sign-in failed")
}

func writeCallback(w http.ResponseWriter, status int, page string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, page)
}

const callbackOKPage = `<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><title>Signed in</title></head>
<body><p>Signed in to Claude. You can close this window.</p></body>
</html>
`

const callbackBadPage = `<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><title>Sign-in failed</title></head>
<body><p>Sign-in could not be completed. You can close this window.</p></body>
</html>
`

func exchangeAuthorizationCode(client *http.Client, endpoint string, body oauthCodeBody, now int64) (oauthCredentials, error) {
	if endpoint == "" {
		endpoint = tokenURL
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return oauthCredentials{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bytes.TrimRight(buf.Bytes(), "\n")))
	if err != nil {
		return oauthCredentials{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Anthropic-Beta", oauthBeta)
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient(client).Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return oauthCredentials{}, signinNetworkError(err, body)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return oauthCredentials{}, signinNetworkError(err, body)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if code := oauthErrorCode(payload); code != "" {
			return oauthCredentials{}, fmt.Errorf("Claude refused this sign-in (%s). The sign-in was not retried.", code)
		}
		return oauthCredentials{}, errors.New("Claude refused this sign-in. The sign-in was not retried.")
	}
	parsed, err := decodeTokenObject(payload)
	if err != nil {
		return oauthCredentials{}, errors.New("Claude answered the sign-in but the response could not be read. The sign-in was not retried.")
	}
	return credentialsFromToken(parsed, now)
}

func signinNetworkError(err error, body oauthCodeBody) error {
	detail := "unknown network error"
	if err != nil {
		detail = err.Error()
	}
	redacted := clip(RedactSecrets(detail, []string{body.Code, body.CodeVerifier, body.State}), 200)
	return errors.New("Could not finish Claude sign-in. The sign-in was not retried. " + redacted)
}

func decodeTokenObject(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	record, ok := value.(map[string]any)
	if !ok || record == nil {
		return nil, errors.New("token response")
	}
	return record, nil
}

func credentialsFromToken(parsed map[string]any, now int64) (oauthCredentials, error) {
	access, _ := parsed["access_token"].(string)
	access = strings.TrimSpace(access)
	if access == "" {
		return oauthCredentials{}, errors.New("Claude's token endpoint did not return an access token. The sign-in was not retried.")
	}
	creds := oauthCredentials{
		AccessToken: access,
		ExpiresAt:   now + defaultExpiresInSeconds*1000,
		Scopes:      scopesFromToken(parsed),
	}
	if refresh, ok := parsed["refresh_token"].(string); ok && strings.TrimSpace(refresh) != "" {
		creds.RefreshToken = refresh
	}
	if n, ok := jsonNumber(parsed["expires_in"]); ok && n > 0 {
		creds.ExpiresAt = now + int64(n*1000)
	}
	if n, ok := jsonNumber(parsed["refresh_token_expires_in"]); ok && n > 0 {
		creds.RefreshTokenExpiresAt = now + int64(n*1000)
	}
	return creds, nil
}

func scopesFromToken(parsed map[string]any) []string {
	raw, _ := parsed["scope"].(string)
	parts := strings.Fields(raw)
	if len(parts) == 0 {
		return defaultLoginScopes()
	}
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		if !scopeItemRE.MatchString(part) {
			return defaultLoginScopes()
		}
		clean = append(clean, part)
	}
	return clean
}

func defaultLoginScopes() []string {
	return []string{"user:profile", "user:inference"}
}

func appCredentialsFile(options LoadOptions) (string, error) {
	root := options.ConfigHome
	if root == "" {
		var err error
		root, err = os.UserConfigDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(root, appConfigFolder, "credentials.json"), nil
}

func readAppCredentials(options LoadOptions) (storedLogin, bool, error) {
	filePath, err := appCredentialsFile(options)
	if err != nil {
		return storedLogin{}, false, nil
	}
	text, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return storedLogin{}, false, nil
		}
		return storedLogin{}, false, artifactError(errAuth, fmt.Sprintf("The mcp-claude-artifact credentials file could not be read (%s). Run `mcp-claude-artifact login`.", filePath))
	}
	login, err := parseStored(string(text), "app", filePath, "file:"+filePath, "", false)
	if err != nil {
		return storedLogin{}, false, err
	}
	return login, true, nil
}

func saveAppCredentials(path string, creds oauthCredentials) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(oauthCredentialDocument{ClaudeAiOauth: creds}); err != nil {
		return err
	}
	return replaceCredentialsFile(path, buf.String())
}

func browserCommand(goos, rawURL string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{rawURL}
	case "windows":
		// rundll32 takes the URL as an argument, so a shell is not involved.
		// `cmd /c start "" <url>` is the other Windows opener.
		return "rundll32", []string{"url.dll,FileProtocolHandler", rawURL}
	default:
		return "xdg-open", []string{rawURL}
	}
}

func openBrowser(rawURL string) error {
	name, args := browserCommand(runtime.GOOS, rawURL)
	cmd := exec.Command(name, args...)
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
