package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Reads a Claude login for the developer running Cursor.
// Order: CLAUDE_CODE_OAUTH_TOKEN, credentials saved by `mcp-claude-artifact login`,
// then the Claude Code credential store (macOS Keychain, then .credentials.json).
// An expired access token is renewed with the refresh token stored beside it
// and written back to that same store.
// Nothing under the project directory is used for credentials.
// CLAUDE_CODE_OAUTH_TOKEN is used as-is: a setup token has no refresh token.

const keychainService = "Claude Code-credentials"

// Public OAuth client id shipped in Claude Code. It is not a secret.
const claudeCodeOAuthClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
const tokenURL = "https://platform.claude.com/v1/oauth/token"

// Refresh a minute early so a multi-file read does not expire mid-request.
const expirySkewMS int64 = 60_000

// Claude Code access tokens last 8 hours when the response omits expires_in.
const defaultExpiresInSeconds int64 = 8 * 60 * 60

// LoadOptions controls where a Claude Code login is read and how it is refreshed.
type LoadOptions struct {
	// Env, when non-nil, replaces the process environment.
	Env map[string]string
	// Now, when non-nil, is the clock in Unix milliseconds.
	Now *int64
	// Home overrides the user profile directory.
	Home string
	// ConfigHome overrides os.UserConfigDir() for mcp-claude-artifact/credentials.json.
	// Empty uses os.UserConfigDir().
	ConfigHome string
	// ReadKeychain, when non-nil, replaces the macOS Keychain read.
	ReadKeychain func() (string, error)
	// WriteKeychain, when non-nil, replaces the macOS Keychain update.
	WriteKeychain func(account, jsonText string) error
	// Platform is "darwin", "linux", or "win32". Empty uses the current OS.
	Platform string
	// HTTP, when non-nil, replaces the client used for the token endpoint.
	HTTP *http.Client
	// ForceRefresh renews even when the stored access token still looks valid.
	// Used after HTTP 401.
	ForceRefresh bool
}

// ClaudeSession is the access token for one tool call.
type ClaudeSession struct {
	AccessToken string
	// Refresh is set when a stored refresh token can replace a rejected access token.
	Refresh func(context.Context) (string, error)
}

type storedLogin struct {
	accessToken        string
	refreshToken       string
	hasRefresh         bool
	expiresAt          int64
	hasExpiry          bool
	refreshExpiresAt   int64
	hasRefreshExpiry   bool
	source             string
	root               *jVal
	container          *jVal
	accessKey          string
	refreshKey         string
	filePath           string
	keychainAccount    string
	hasKeychainAccount bool
	cacheKey           string
}

type memEntry struct {
	accessToken string
	expiresAt   int64
}

type authFlight struct {
	done  chan struct{}
	token string
	err   error
}

var (
	authMu   sync.Mutex
	authMem  = map[string]memEntry{}
	inflight = map[string]*authFlight{}
)

var productionClient = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return errors.New("redirects are not allowed")
	},
}

// ResetClaudeAuthState drops in-process refresh state.
// Tests use this so one case cannot leak into the next.
func ResetClaudeAuthState() {
	authMu.Lock()
	defer authMu.Unlock()
	authMem = map[string]memEntry{}
	inflight = map[string]*authFlight{}
}

// LoadClaudeToken returns the current access token without refreshing it.
func LoadClaudeToken(options LoadOptions) (string, error) {
	login, err := readLogin(options)
	if err != nil {
		return "", err
	}
	now := options.now()
	if login.source != "env" && login.hasExpiry && login.expiresAt <= now {
		return "", artifactError(errAuth, "The Claude login stored on this machine has expired. Run `claude /login`.")
	}
	return login.accessToken, nil
}

// ResolveClaudeSession returns an access token, refreshing it when it is due.
func ResolveClaudeSession(options LoadOptions) (ClaudeSession, error) {
	now := options.now()
	login, err := readLogin(options)
	if err != nil {
		return ClaudeSession{}, err
	}
	if login.source == "env" {
		return ClaudeSession{AccessToken: login.accessToken}, nil
	}
	canRefresh := login.hasRefresh
	if !options.ForceRefresh {
		if cached, ok := rememberGet(login.cacheKey); ok && cached.expiresAt > now+expirySkewMS {
			return sessionFrom(cached.accessToken, options, canRefresh), nil
		}
		if !login.needsRefresh(now) {
			exp := now + defaultExpiresInSeconds*1000
			if login.hasExpiry {
				exp = login.expiresAt
			}
			remember(login.cacheKey, login.accessToken, exp)
			return sessionFrom(login.accessToken, options, canRefresh), nil
		}
	}
	if !login.hasRefresh {
		if options.ForceRefresh {
			return ClaudeSession{}, artifactError(errAuth, "Claude rejected this login and no refresh token is stored. Run `claude /login`.")
		}
		return ClaudeSession{}, artifactError(errAuth, "The Claude login stored on this machine has expired and has no refresh token. Run `claude /login`.")
	}
	if login.hasRefreshExpiry && login.refreshExpiresAt <= now {
		return ClaudeSession{}, artifactError(errAuth, "The Claude refresh token stored on this machine has expired. Run `claude /login`.")
	}
	accessToken, err := singleFlight(login.cacheKey, func() (string, error) {
		return refreshAndStore(login, options, now)
	})
	if err != nil {
		return ClaudeSession{}, err
	}
	return sessionFrom(accessToken, options, true), nil
}

func sessionFrom(accessToken string, options LoadOptions, canRefresh bool) ClaudeSession {
	if !canRefresh {
		return ClaudeSession{AccessToken: accessToken}
	}
	return ClaudeSession{
		AccessToken: accessToken,
		Refresh: func(context.Context) (string, error) {
			next := options
			next.ForceRefresh = true
			session, err := ResolveClaudeSession(next)
			if err != nil {
				return "", err
			}
			return session.AccessToken, nil
		},
	}
}

func (login storedLogin) needsRefresh(now int64) bool {
	return login.hasExpiry && login.expiresAt <= now+expirySkewMS
}

func remember(key, accessToken string, expiresAt int64) {
	authMu.Lock()
	authMem[key] = memEntry{accessToken: accessToken, expiresAt: expiresAt}
	authMu.Unlock()
}

func rememberGet(key string) (memEntry, bool) {
	authMu.Lock()
	defer authMu.Unlock()
	entry, ok := authMem[key]
	return entry, ok
}

func singleFlight(key string, work func() (string, error)) (string, error) {
	authMu.Lock()
	if existing, ok := inflight[key]; ok {
		authMu.Unlock()
		<-existing.done
		return existing.token, existing.err
	}
	flight := &authFlight{done: make(chan struct{})}
	inflight[key] = flight
	authMu.Unlock()

	token, err := work()
	flight.token = token
	flight.err = err

	authMu.Lock()
	if inflight[key] == flight {
		delete(inflight, key)
	}
	authMu.Unlock()
	close(flight.done)
	return token, err
}

func refreshAndStore(login storedLogin, options LoadOptions, now int64) (string, error) {
	if login.source == "keychain" && !login.hasKeychainAccount {
		return "", artifactError(errAuth, "The Claude login in the macOS Keychain is expired, and this server cannot tell which Keychain item to update. Open Claude Code so it can refresh the login.")
	}
	refreshToken := login.refreshToken
	req, err := newRefreshRequest(login, refreshToken)
	if err != nil {
		return "", artifactError(errNetwork, refreshNetworkMessage(err, refreshToken, login.accessToken))
	}
	resp, err := httpClient(options.HTTP).Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return "", artifactError(errNetwork, refreshNetworkMessage(err, refreshToken, login.accessToken))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", artifactError(errNetwork, refreshNetworkMessage(err, refreshToken, login.accessToken))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errorCode := oauthErrorCode(body)
		if errorCode == "invalid_grant" {
			if latest, ok := reread(login, options); ok && latest.accessToken != login.accessToken && !latest.needsRefresh(options.now()) {
				exp := options.now() + defaultExpiresInSeconds*1000
				if latest.hasExpiry {
					exp = latest.expiresAt
				}
				remember(login.cacheKey, latest.accessToken, exp)
				return latest.accessToken, nil
			}
		}
		code := ""
		if errorCode != "" {
			code = " (" + errorCode + ")"
		}
		return "", artifactError(errAuth, "Claude refused to refresh this login"+code+". Run `claude /login`. The refresh was not retried.")
	}
	parsed, err := readTokenResponse(body)
	if err != nil {
		return "", err
	}
	accessValue, _ := parsed["access_token"].(string)
	if strings.TrimSpace(accessValue) == "" {
		return "", artifactError(errAuth, "Claude's token endpoint did not return an access token. Run `claude /login`. The refresh was not retried.")
	}
	accessToken := accessValue
	nextRefresh := refreshToken
	if refreshValue, ok := parsed["refresh_token"].(string); ok && strings.TrimSpace(refreshValue) != "" {
		nextRefresh = refreshValue
	}
	expiresIn := float64(defaultExpiresInSeconds)
	if n, ok := jsonNumber(parsed["expires_in"]); ok && n > 0 {
		expiresIn = n
	}
	expiresAt := now + int64(expiresIn*1000)
	applyTokens(&login, accessToken, nextRefresh, expiresAt, parsed, now)
	if err := persist(login, options); err != nil {
		fmt.Fprint(os.Stderr, "claude-artifact-mcp: the Claude login was refreshed but could not be stored. Run claude /login if the next session fails.\n")
	}
	remember(login.cacheKey, accessToken, expiresAt)
	return accessToken, nil
}

func refreshNetworkMessage(err error, refreshToken, accessToken string) string {
	detail := "unknown network error"
	if err != nil {
		detail = err.Error()
	}
	redacted := clip(RedactSecrets(detail, []string{refreshToken, accessToken}), 200)
	return "Could not refresh the Claude login. The refresh was not retried, because a refresh token can only be used once. " + redacted
}

func newRefreshRequest(login storedLogin, refreshToken string) (*http.Request, error) {
	payload := refreshBody(login, refreshToken)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, tokenURL, bytes.NewReader(bytes.TrimRight(buf.Bytes(), "\n")))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Anthropic-Beta", oauthBeta)
	req.Header.Set("User-Agent", userAgent)
	return req, nil
}

type oauthRefreshBody struct {
	GrantType    string `json:"grant_type"`
	RefreshToken string `json:"refresh_token"`
	ClientID     string `json:"client_id"`
	Scope        string `json:"scope,omitempty"`
}

func refreshBody(login storedLogin, refreshToken string) oauthRefreshBody {
	body := oauthRefreshBody{
		GrantType:    "refresh_token",
		RefreshToken: refreshToken,
		ClientID:     claudeCodeOAuthClientID,
	}
	if scope := storedScope(login); scope != "" {
		body.Scope = scope
	}
	return body
}

func storedScope(login storedLogin) string {
	scopes := login.container.get("scopes")
	if scopes == nil || scopes.typ != jArr || len(scopes.arr) == 0 {
		return ""
	}
	clean := make([]string, 0, len(scopes.arr))
	for _, item := range scopes.arr {
		if item == nil || item.typ != jStr || !scopeItemRE.MatchString(item.str) {
			return ""
		}
		clean = append(clean, item.str)
	}
	return strings.Join(clean, " ")
}

var scopeItemRE = regexp.MustCompile(`^[A-Za-z0-9:_./-]+$`)

func readTokenResponse(body []byte) (map[string]any, error) {
	fail := artifactError(errAuth, "Claude answered the token refresh but the response could not be read. Run `claude /login`. The refresh was not retried.")
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, fail
	}
	record, ok := value.(map[string]any)
	if !ok || record == nil {
		return nil, fail
	}
	access, _ := record["access_token"].(string)
	if strings.TrimSpace(access) == "" {
		return nil, fail
	}
	return record, nil
}

var oauthCodeRE = regexp.MustCompile(`^[a-z0-9_]+$`)

func oauthErrorCode(body []byte) string {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return ""
	}
	record, ok := value.(map[string]any)
	if !ok || record == nil {
		return ""
	}
	errorCode, _ := record["error"].(string)
	if oauthCodeRE.MatchString(errorCode) {
		return errorCode
	}
	return ""
}

func jsonNumber(value any) (float64, bool) {
	switch n := value.(type) {
	case json.Number:
		f, err := n.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

func applyTokens(login *storedLogin, accessToken, refreshToken string, expiresAt int64, parsed map[string]any, now int64) {
	container := login.container
	if container == nil || login.accessKey == "" {
		return
	}
	container.set(login.accessKey, jString(accessToken))
	refreshKey := login.refreshKey
	if refreshKey == "" {
		refreshKey = "refreshToken"
	}
	container.set(refreshKey, jString(refreshToken))
	container.set("expiresAt", jNumber(expiresAt))
	if refreshIn, ok := jsonNumber(parsed["refresh_token_expires_in"]); ok && refreshIn > 0 {
		next := now + int64(refreshIn*1000)
		if !login.hasRefreshExpiry || next < login.refreshExpiresAt {
			container.set("refreshTokenExpiresAt", jNumber(next))
		}
	}
}

func persist(login storedLogin, options LoadOptions) error {
	if login.root == nil {
		return errors.New("missing credentials document")
	}
	jsonText := login.root.stringify() + "\n"
	if login.source == "file" || login.source == "app" {
		if login.filePath == "" {
			return errors.New("missing credentials path")
		}
		return replaceCredentialsFile(login.filePath, jsonText)
	}
	if login.source == "keychain" {
		account := login.keychainAccount
		if !login.hasKeychainAccount {
			account = options.configDir()
		}
		if options.WriteKeychain != nil {
			return options.WriteKeychain(account, jsonText)
		}
		return writeMacKeychain(account, jsonText)
	}
	return nil
}

func replaceCredentialsFile(file, jsonText string) error {
	temporary := fmt.Sprintf("%s.%d.new", file, os.Getpid())
	if err := os.WriteFile(temporary, []byte(jsonText), 0o600); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Chmod(temporary, 0o600); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, file); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return os.Chmod(file, 0o600)
}

func reread(login storedLogin, options LoadOptions) (storedLogin, bool) {
	if (login.source == "file" || login.source == "app") && login.filePath != "" {
		text, err := os.ReadFile(login.filePath)
		if err != nil {
			return storedLogin{}, false
		}
		parsed, err := parseStored(string(text), login.source, login.filePath, login.cacheKey, "", false)
		if err != nil {
			return storedLogin{}, false
		}
		return parsed, true
	}
	if login.source == "keychain" {
		var blob string
		var err error
		if options.ReadKeychain != nil {
			blob, err = options.ReadKeychain()
			if err != nil {
				return storedLogin{}, false
			}
		} else {
			account := login.keychainAccount
			if !login.hasKeychainAccount {
				account = options.configDir()
			}
			secret, _ := readMacKeychain(account)
			blob = secret
		}
		if strings.TrimSpace(blob) == "" {
			return storedLogin{}, false
		}
		parsed, err := parseStored(blob, "keychain", "", login.cacheKey, login.keychainAccount, login.hasKeychainAccount)
		if err != nil {
			return storedLogin{}, false
		}
		return parsed, true
	}
	return storedLogin{}, false
}

func readLogin(options LoadOptions) (storedLogin, error) {
	if fromEnv := strings.TrimSpace(options.getenv("CLAUDE_CODE_OAUTH_TOKEN")); fromEnv != "" {
		return storedLogin{accessToken: fromEnv, source: "env", cacheKey: "env"}, nil
	}
	if login, ok, err := readAppCredentials(options); err != nil {
		return storedLogin{}, err
	} else if ok {
		return login, nil
	}
	directory := options.configDir()
	filePath := filepath.Join(directory, ".credentials.json")
	platform := options.platform()
	if options.ReadKeychain != nil || platform == "darwin" {
		var secret, account string
		var err error
		if options.ReadKeychain != nil {
			secret, err = options.ReadKeychain()
			if err != nil {
				return storedLogin{}, err
			}
			account = directory
		} else {
			secret, account = readMacKeychain(directory)
		}
		if strings.TrimSpace(secret) != "" {
			return parseStored(secret, "keychain", "", "keychain:"+directory, account, account != "")
		}
	}
	text, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return storedLogin{}, missingLogin(filePath, platform)
		}
		return storedLogin{}, artifactError(errAuth, fmt.Sprintf("The Claude credentials file could not be read (%s). Run `claude /login`.", filePath))
	}
	return parseStored(string(text), "file", filePath, "file:"+filePath, "", false)
}

func (o LoadOptions) getenv(key string) string {
	if o.Env != nil {
		return o.Env[key]
	}
	return os.Getenv(key)
}

func (o LoadOptions) now() int64 {
	if o.Now != nil {
		return *o.Now
	}
	return time.Now().UnixMilli()
}

func (o LoadOptions) platform() string {
	if o.Platform != "" {
		return o.Platform
	}
	return currentPlatform()
}

func currentPlatform() string {
	if runtime.GOOS == "windows" {
		return "win32"
	}
	return runtime.GOOS
}

func (o LoadOptions) homeDir() string {
	if o.Home != "" {
		return o.Home
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return dir
}

func (o LoadOptions) configDir() string {
	if configured := strings.TrimSpace(o.getenv("CLAUDE_CONFIG_DIR")); configured != "" {
		return configured
	}
	return filepath.Join(o.homeDir(), ".claude")
}

func missingLogin(filePath, platform string) *ArtifactError {
	var where string
	switch platform {
	case "win32":
		where = fmt.Sprintf(`On Windows the file is %%USERPROFILE%%\.claude\.credentials.json (%s).`, filePath)
	case "darwin":
		where = fmt.Sprintf("On macOS the Keychain service %q is checked first, then %s.", keychainService, filePath)
	default:
		where = fmt.Sprintf("On Linux the file is %s.", filePath)
	}
	return artifactError(errAuth, "No Claude login found. Run `mcp-claude-artifact login` or `claude auth login` on this machine, then try again. This server uses that claude.ai OAuth login. ANTHROPIC_API_KEY is a different credential and is not accepted. Browser cookies are not read. "+where)
}

func parseStored(text, source, filePath, cacheKey, keychainAccount string, hasKeychainAccount bool) (storedLogin, error) {
	root, err := parseJSONDoc(text)
	if err != nil {
		return storedLogin{}, credentialsProblem(source, "json")
	}
	found := findAccessToken(root)
	if found == nil {
		return storedLogin{}, credentialsProblem(source, "token")
	}
	if cacheKey == "" {
		if filePath != "" {
			cacheKey = "file:" + filePath
		} else {
			cacheKey = "keychain"
		}
	}
	login := storedLogin{
		accessToken:        found.accessToken,
		source:             source,
		root:               root,
		container:          found.container,
		accessKey:          found.accessKey,
		cacheKey:           cacheKey,
		hasKeychainAccount: hasKeychainAccount,
		keychainAccount:    keychainAccount,
	}
	if found.hasRefresh {
		login.refreshToken = found.refreshToken
		login.hasRefresh = true
		login.refreshKey = found.refreshKey
	}
	if found.hasExpiry {
		login.expiresAt = found.expiresAt
		login.hasExpiry = true
	}
	if found.hasRefreshExpiry {
		login.refreshExpiresAt = found.refreshExpiresAt
		login.hasRefreshExpiry = true
	}
	if filePath != "" {
		login.filePath = filePath
	}
	return login, nil
}

func credentialsProblem(source, problem string) *ArtifactError {
	switch source {
	case "keychain":
		if problem == "json" {
			return artifactError(errAuth, "The macOS Keychain entry for Claude Code is not valid JSON. Run `claude /login`.")
		}
		return artifactError(errAuth, "The macOS Keychain entry for Claude Code has no access token. Run `claude /login`.")
	case "app":
		if problem == "json" {
			return artifactError(errAuth, "The mcp-claude-artifact credentials file is not valid JSON. Run `mcp-claude-artifact login`.")
		}
		return artifactError(errAuth, "The mcp-claude-artifact credentials file has no access token. Run `mcp-claude-artifact login`.")
	default:
		if problem == "json" {
			return artifactError(errAuth, "The Claude credentials file is not valid JSON. Run `claude /login`.")
		}
		return artifactError(errAuth, "The Claude credentials file has no access token. Run `claude /login`.")
	}
}

type foundToken struct {
	accessToken      string
	accessKey        string
	refreshToken     string
	refreshKey       string
	hasRefresh       bool
	expiresAt        int64
	hasExpiry        bool
	refreshExpiresAt int64
	hasRefreshExpiry bool
	container        *jVal
	rank             int
}

func findAccessToken(root *jVal) *foundToken {
	var found []foundToken
	walkTokens(root, "", &found)
	sort.SliceStable(found, func(i, j int) bool { return found[i].rank < found[j].rank })
	if len(found) == 0 {
		return nil
	}
	return &found[0]
}

func walkTokens(value *jVal, parent string, found *[]foundToken) {
	if value == nil {
		return
	}
	switch value.typ {
	case jObj:
		for _, pair := range value.obj {
			normalized := normalizeKey(pair.key)
			if normalized == "accesstoken" && pair.val != nil && pair.val.typ == jStr && strings.TrimSpace(pair.val.str) != "" {
				item := foundToken{
					accessToken: pair.val.str,
					accessKey:   pair.key,
					container:   value,
					rank:        1,
				}
				if parent == "claudeaioauth" || parent == "oauth" {
					item.rank = 0
				}
				if key, refresh, ok := findRefresh(value); ok {
					item.refreshToken = refresh
					item.refreshKey = key
					item.hasRefresh = true
				}
				if exp, ok := expiryOf(firstVal(value.get("expiresAt"), value.get("expires_at"))); ok {
					item.expiresAt = exp
					item.hasExpiry = true
				}
				if exp, ok := expiryOf(firstVal(value.get("refreshTokenExpiresAt"), value.get("refresh_token_expires_at"))); ok {
					item.refreshExpiresAt = exp
					item.hasRefreshExpiry = true
				}
				*found = append(*found, item)
			} else {
				walkTokens(pair.val, normalized, found)
			}
		}
	case jArr:
		for i, child := range value.arr {
			walkTokens(child, strconvI(i), found)
		}
	}
}

func firstVal(values ...*jVal) *jVal {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func findRefresh(record *jVal) (string, string, bool) {
	if record == nil {
		return "", "", false
	}
	for _, pair := range record.obj {
		if normalizeKey(pair.key) == "refreshtoken" && pair.val != nil && pair.val.typ == jStr && strings.TrimSpace(pair.val.str) != "" {
			return pair.key, pair.val.str, true
		}
	}
	return "", "", false
}

func normalizeKey(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(key), "-", ""), "_", "")
}

func expiryOf(value *jVal) (int64, bool) {
	number, ok := value.number()
	if !ok {
		return 0, false
	}
	if number < 1e12 {
		return int64(number * 1000), true
	}
	return int64(number), true
}

func readMacKeychain(accountHint string) (secret, account string) {
	if scoped, ok := readKeychainPassword(accountHint); ok {
		return scoped, accountHint
	}
	anySecret, ok := readKeychainPassword("")
	if !ok {
		return "", ""
	}
	discovered := discoverKeychainAccount()
	// An empty account means the secret was readable but the item cannot be updated in place.
	// Refresh must stop before calling the token endpoint, or the stored login can be locked out.
	return anySecret, discovered
}

func readKeychainPassword(account string) (string, bool) {
	args := []string{"find-generic-password", "-s", keychainService}
	if account != "" {
		args = append(args, "-a", account)
	}
	args = append(args, "-w")
	output, ok := runSecurity(args)
	if !ok {
		return "", false
	}
	output = strings.TrimSpace(output)
	if output == "" {
		return "", false
	}
	return output, true
}

func discoverKeychainAccount() string {
	output, ok := runSecurity([]string{"find-generic-password", "-s", keychainService})
	if !ok {
		return ""
	}
	return keychainAccountFromDump(output)
}

var keychainAcctRE = regexp.MustCompile(`"acct"<blob>="((?:\\.|[^"\\])*)"`)

// KeychainAccountFromDump reads the Keychain item account from `security find-generic-password` text.
// The password is not in that text.
func KeychainAccountFromDump(output string) string {
	return keychainAccountFromDump(output)
}

func keychainAccountFromDump(output string) string {
	match := keychainAcctRE.FindStringSubmatch(output)
	if len(match) < 2 || match[1] == "" {
		return ""
	}
	account := unescapeKeychain(match[1])
	if strings.TrimSpace(account) == "" {
		return ""
	}
	return account
}

func unescapeKeychain(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func writeMacKeychain(account, jsonText string) error {
	_, err := runSecurityErr([]string{"add-generic-password", "-U", "-s", keychainService, "-a", account, "-w", jsonText})
	return err
}

func runSecurity(args []string) (string, bool) {
	output, err := runSecurityErr(args)
	if err != nil {
		return "", false
	}
	return output, true
}

func runSecurityErr(args []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "security", args...)
	cmd.Stdin = nil
	cmd.Stderr = io.Discard
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	return stdout.String(), err
}

func httpClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return productionClient
}

func clip(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

func strconvI(i int) string {
	return fmt.Sprintf("%d", i)
}
