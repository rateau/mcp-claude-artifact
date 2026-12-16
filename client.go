package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// ArtifactFileInfo is one published file in a listing.
type ArtifactFileInfo struct {
	Path        string   `json:"path"`
	ContentType string   `json:"contentType"`
	Text        bool     `json:"text"`
	OfType      bool     `json:"ofType"`
	Size        *float64 `json:"size,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
}

// ArtifactListing is the result of list_artifact_files.
type ArtifactListing struct {
	Slug    string             `json:"slug"`
	URL     string             `json:"url"`
	Version string             `json:"version"`
	Files   []ArtifactFileInfo `json:"files"`
	Title   string             `json:"title,omitempty"`
}

// ArtifactTextFile is one UTF-8 source file.
type ArtifactTextFile struct {
	Path        string `json:"path"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	Content     string `json:"content"`
	SHA256      string `json:"sha256,omitempty"`
}

// ArtifactReadFile is the result of read_artifact_file.
// Size is the full file. Content is the full file, or one page when offset or limit is set.
type ArtifactReadFile struct {
	Slug        string `json:"slug"`
	URL         string `json:"url"`
	Version     string `json:"version"`
	Path        string `json:"path"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	Content     string `json:"content"`
	SHA256      string `json:"sha256,omitempty"`
	StartLine   *int   `json:"startLine,omitempty"`
	EndLine     *int   `json:"endLine,omitempty"`
	TotalLines  *int   `json:"totalLines,omitempty"`
	HasMore     *bool  `json:"hasMore,omitempty"`
}

// FileQuery selects one published file and, optionally, a line page.
// Paginate is set when the caller passed offset or limit.
// Offset is a 1-based start line; 0 means the first line. Limit 0 means no line cap.
type FileQuery struct {
	Path     string
	Offset   int
	Limit    int
	Paginate bool
}

// SourcesQuery selects which text files read_artifact_sources inlines.
// Paths are exact paths or globs. Exclude are globs. Empty lists leave that filter off.
type SourcesQuery struct {
	IncludeTypeFiles bool
	Paths            []string
	Exclude          []string
}

// SkippedFile is a file read_artifact_sources did not inline.
type SkippedFile struct {
	Path        string   `json:"path"`
	Reason      string   `json:"reason"`
	ContentType string   `json:"contentType"`
	Size        *float64 `json:"size,omitempty"`
	Hint        string   `json:"hint,omitempty"`
}

// ArtifactSources is the result of read_artifact_sources.
type ArtifactSources struct {
	Slug    string             `json:"slug"`
	URL     string             `json:"url"`
	Version string             `json:"version"`
	Files   []ArtifactTextFile `json:"files"`
	Title   string             `json:"title,omitempty"`
	Skipped []SkippedFile      `json:"skipped"`
}

// ClientOptions configures artifact API calls. HTTP and APIOrigin are test hooks.
// Production always uses https://api.anthropic.com.
type ClientOptions struct {
	Token string
	// Refresh is called once after the artifact API rejects the access token.
	Refresh   func(context.Context) (string, error)
	HTTP      *http.Client
	APIOrigin string
}

type manifestEntry struct {
	path        string
	size        *float64
	contentType string
	sha256      string
	ofType      bool
}

type bootInfo struct {
	version     string
	title       string
	assetToken  string
	allowSource bool
	files       []manifestEntry
}

var (
	versionRE   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	sha256HexRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ListArtifactFiles lists the published files of one artifact.
func ListArtifactFiles(artifact string, options ClientOptions) (ArtifactListing, error) {
	ref, err := ParseArtifactRef(artifact)
	if err != nil {
		return ArtifactListing{}, err
	}
	return newReader(ref, options).listing(context.Background())
}

// ReadArtifactFile returns the UTF-8 source of one published file.
func ReadArtifactFile(artifact string, query FileQuery, options ClientOptions) (ArtifactReadFile, error) {
	ref, err := ParseArtifactRef(artifact)
	if err != nil {
		return ArtifactReadFile{}, err
	}
	return newReader(ref, options).readFile(context.Background(), query)
}

// ReadArtifactSources returns the artifact's text sources.
func ReadArtifactSources(artifact string, query SourcesQuery, options ClientOptions) (ArtifactSources, error) {
	ref, err := ParseArtifactRef(artifact)
	if err != nil {
		return ArtifactSources{}, err
	}
	return newReader(ref, options).readSources(context.Background(), query)
}

type reader struct {
	ref         ArtifactRef
	options     ClientOptions
	accessToken string
	authRetried bool
	bootReady   bool
	bootVal     *bootInfo
	bootErr     error
}

func newReader(ref ArtifactRef, options ClientOptions) *reader {
	return &reader{ref: ref, options: options, accessToken: options.Token}
}

func (r *reader) listing(ctx context.Context) (ArtifactListing, error) {
	boot, err := r.boot(ctx)
	if err != nil {
		return ArtifactListing{}, err
	}
	return r.describe(boot), nil
}

func (r *reader) readFile(ctx context.Context, query FileQuery) (ArtifactReadFile, error) {
	boot, err := r.boot(ctx)
	if err != nil {
		return ArtifactReadFile{}, err
	}
	entry, err := r.entry(boot, query.Path)
	if err != nil {
		return ArtifactReadFile{}, err
	}
	file, page, err := r.loadText(ctx, boot, entry, pageRequest{
		enabled: query.Paginate,
		offset:  query.Offset,
		limit:   query.Limit,
	})
	if err != nil {
		return ArtifactReadFile{}, err
	}
	out := ArtifactReadFile{
		Slug:        r.ref.Slug,
		URL:         r.ref.CanonicalURL,
		Version:     boot.version,
		Path:        file.Path,
		ContentType: file.ContentType,
		Size:        file.Size,
		Content:     file.Content,
		SHA256:      file.SHA256,
	}
	if page != nil {
		out.StartLine = intPtr(page.startLine)
		out.EndLine = intPtr(page.endLine)
		out.TotalLines = intPtr(page.totalLines)
		out.HasMore = boolPtr(page.hasMore)
	}
	return out, nil
}

func (r *reader) readSources(ctx context.Context, query SourcesQuery) (ArtifactSources, error) {
	filter, err := newPathFilter(query.Paths, query.Exclude)
	if err != nil {
		return ArtifactSources{}, err
	}
	boot, err := r.boot(ctx)
	if err != nil {
		return ArtifactSources{}, err
	}
	files := make([]ArtifactTextFile, 0)
	skipped := make([]SkippedFile, 0)
	var total int64
	for _, entry := range boot.files {
		if !filter.allows(entry.path) {
			continue
		}
		if entry.ofType && !query.IncludeTypeFiles {
			skipped = append(skipped, skipEntry(entry, "of_type"))
			continue
		}
		if !isTextType(entry.contentType) {
			skipped = append(skipped, skipEntry(entry, "binary"))
			continue
		}
		if entry.size != nil && *entry.size > float64(maxTextFileBytes) {
			item := skipEntry(entry, "too_large")
			item.Hint = tooLargeHint(entry, "")
			skipped = append(skipped, item)
			continue
		}
		if entry.size != nil && float64(total)+*entry.size > float64(maxTextTotalBytes) {
			item := skipEntry(entry, "too_large")
			item.Hint = totalLimitHint()
			skipped = append(skipped, item)
			continue
		}
		file, _, err := r.loadText(ctx, boot, entry, pageRequest{})
		if err != nil {
			var ae *ArtifactError
			if errors.As(err, &ae) && (ae.Code == errBinary || ae.Code == errTooLarge) {
				item := skipEntry(entry, string(ae.Code))
				if ae.Code == errTooLarge {
					item.Hint = tooLargeHint(entry, ae.Message)
				}
				skipped = append(skipped, item)
				continue
			}
			return ArtifactSources{}, err
		}
		if total+file.Size > maxTextTotalBytes {
			item := skipEntry(entry, "too_large")
			item.Hint = totalLimitHint()
			skipped = append(skipped, item)
			continue
		}
		total += file.Size
		files = append(files, file)
	}
	described := r.describe(boot)
	return ArtifactSources{
		Slug:    described.Slug,
		URL:     described.URL,
		Version: described.Version,
		Files:   files,
		Title:   described.Title,
		Skipped: skipped,
	}, nil
}

func (r *reader) describe(boot *bootInfo) ArtifactListing {
	files := make([]ArtifactFileInfo, 0, len(boot.files))
	for _, entry := range boot.files {
		info := ArtifactFileInfo{
			Path:        entry.path,
			ContentType: entry.contentType,
			Text:        isTextType(entry.contentType),
			OfType:      entry.ofType,
		}
		if entry.size != nil {
			size := *entry.size
			info.Size = &size
		}
		if entry.sha256 != "" {
			info.SHA256 = entry.sha256
		}
		files = append(files, info)
	}
	return ArtifactListing{
		Slug:    r.ref.Slug,
		URL:     r.ref.CanonicalURL,
		Version: boot.version,
		Files:   files,
		Title:   boot.title,
	}
}

func (r *reader) entry(boot *bootInfo, path string) (manifestEntry, error) {
	for _, file := range boot.files {
		if file.path == path {
			return file, nil
		}
	}
	return manifestEntry{}, artifactError(errProtocol, fmt.Sprintf("No file %s in version %s of this artifact. Call list_artifact_files to see the paths.", dq(path), boot.version))
}

type pageRequest struct {
	enabled bool
	offset  int
	limit   int
}

func (r *reader) loadText(ctx context.Context, boot *bootInfo, entry manifestEntry, page pageRequest) (ArtifactTextFile, *textPage, error) {
	if !isTextType(entry.contentType) {
		sizeNote := ""
		if entry.size != nil {
			sizeNote = ", " + formatNumber(*entry.size) + " bytes"
		}
		return ArtifactTextFile{}, nil, artifactError(errBinary, fmt.Sprintf("%s is a binary asset (%s%s). This server returns text source only and does not write the file to disk.", dq(entry.path), entry.contentType, sizeNote))
	}
	if entry.size != nil && *entry.size > float64(maxInMemoryBytes) {
		return ArtifactTextFile{}, nil, artifactError(errTooLarge, fmt.Sprintf("%s is %s bytes, above the %d byte in-memory limit. It was not read and was not written to disk.", dq(entry.path), formatNumber(*entry.size), maxInMemoryBytes))
	}
	body, err := r.download(ctx, boot, entry.path, false)
	if err != nil {
		return ArtifactTextFile{}, nil, err
	}
	if int64(len(body)) > maxInMemoryBytes {
		return ArtifactTextFile{}, nil, artifactError(errTooLarge, fmt.Sprintf("%s is larger than the %d byte in-memory limit. It was not written to disk.", dq(entry.path), maxInMemoryBytes))
	}
	if entry.size != nil && *entry.size != float64(len(body)) {
		return ArtifactTextFile{}, nil, artifactError(errProtocol, fmt.Sprintf("The bytes for %s are %d bytes but the manifest says %s. Nothing was saved.", dq(entry.path), len(body), formatNumber(*entry.size)))
	}
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	if entry.sha256 != "" && entry.sha256 != hash {
		return ArtifactTextFile{}, nil, artifactError(errProtocol, fmt.Sprintf("The bytes for %s do not match the published sha256. Nothing was saved.", dq(entry.path)))
	}
	content, ok := decodeUTF8(body)
	if !ok {
		return ArtifactTextFile{}, nil, artifactError(errBinary, fmt.Sprintf("%s is not valid UTF-8 (%s). This server returns text source only and does not write the file to disk.", dq(entry.path), entry.contentType))
	}
	file := ArtifactTextFile{
		Path:        entry.path,
		ContentType: entry.contentType,
		Size:        int64(len(body)),
	}
	if entry.sha256 != "" {
		file.SHA256 = entry.sha256
	}
	if page.enabled {
		offset := page.offset
		if offset == 0 {
			offset = 1
		}
		paged, err := paginateText(entry.path, content, offset, page.limit)
		if err != nil {
			return ArtifactTextFile{}, nil, err
		}
		file.Content = paged.content
		return file, &paged, nil
	}
	if int64(len(body)) > maxTextFileBytes {
		return ArtifactTextFile{}, nil, artifactError(errTooLarge, responseLimitMessage(entry.path, content))
	}
	file.Content = content
	return file, nil, nil
}

func (r *reader) download(ctx context.Context, boot *bootInfo, path string, refreshed bool) ([]byte, error) {
	quoted, ok := quoteRelativePath(path)
	if !ok {
		return nil, artifactError(errInvalidRef, fmt.Sprintf("%s is not a clean relative path inside the artifact.", dq(path)))
	}
	token, err := requireAssetToken(boot)
	if err != nil {
		return nil, err
	}
	denied := false
	if boot.allowSource {
		sourceURL, err := contentURL(r.ref.Slug, boot.version, "_src/"+quoted, token)
		if err != nil {
			return nil, artifactError(errProtocol, fmt.Sprintf("Reading %s failed with HTTP 0. Nothing was saved.", dq(path)))
		}
		status, body, err := r.readContent(ctx, sourceURL, path)
		if err != nil {
			return nil, err
		}
		if status == 200 && body != nil {
			return body, nil
		}
		denied = status == 401 || status == 403
		if status != 404 && !denied {
			return nil, artifactError(errProtocol, fmt.Sprintf("Reading %s failed with HTTP %d. Nothing was saved.", dq(path), status))
		}
	}
	if denied && !refreshed {
		previous := boot.version
		r.clearBoot()
		again, err := r.boot(ctx)
		if err != nil {
			return nil, err
		}
		if again.version != previous {
			return nil, artifactError(errProtocol, fmt.Sprintf("The artifact changed while it was being read (version %s, then %s). Call the tool again. Nothing was saved.", previous, again.version))
		}
		return r.download(ctx, again, path, true)
	}
	servedPath := quoted
	if path == "index.html" {
		servedPath = ""
	}
	servedURL, err := contentURL(r.ref.Slug, boot.version, servedPath, token)
	if err != nil {
		return nil, artifactError(errProtocol, fmt.Sprintf("Reading %s failed with HTTP 0. Nothing was saved.", dq(path)))
	}
	status, body, err := r.readContent(ctx, servedURL, path)
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		if !refreshed {
			previous := boot.version
			r.clearBoot()
			again, err := r.boot(ctx)
			if err != nil {
				return nil, err
			}
			if again.version != previous {
				return nil, artifactError(errProtocol, fmt.Sprintf("The artifact changed while it was being read (version %s, then %s). Call the tool again. Nothing was saved.", previous, again.version))
			}
			return r.download(ctx, again, path, true)
		}
		return nil, artifactError(errForbidden, fmt.Sprintf("Claude refused the file %s (HTTP %d). This account can see the artifact but not its source. Nothing was saved.", dq(path), status))
	}
	if status != 200 || body == nil {
		return nil, artifactError(errProtocol, fmt.Sprintf("Reading %s failed with HTTP %d. Nothing was saved.", dq(path), status))
	}
	if path == "index.html" {
		if text, ok := decodeUTF8(body); ok {
			return []byte(StripServedPage(text)), nil
		}
	}
	return body, nil
}

func requireAssetToken(boot *bootInfo) (string, error) {
	if boot.assetToken == "" {
		return "", artifactError(errForbidden, "This login cannot read the artifact's files. Claude did not issue a file token (for example a public artifact owned by another organization). Nothing was saved.")
	}
	return boot.assetToken, nil
}

func (r *reader) boot(ctx context.Context) (*bootInfo, error) {
	if !r.bootReady {
		r.bootVal, r.bootErr = r.loadBoot(ctx)
		r.bootReady = true
	}
	return r.bootVal, r.bootErr
}

func (r *reader) clearBoot() {
	r.bootReady = false
	r.bootVal = nil
	r.bootErr = nil
}

func (r *reader) loadBoot(ctx context.Context) (*bootInfo, error) {
	origin := strings.TrimRight(r.options.APIOrigin, "/")
	if origin == "" {
		origin = apiOrigin
	}
	endpoint, err := url.Parse(origin + "/api/frame/" + r.ref.Slug)
	if err != nil {
		return nil, r.apiNetwork(err)
	}
	query := endpoint.Query()
	query.Set("via", "model_read")
	if r.ref.ShareKey != "" {
		query.Set("sk", r.ref.ShareKey)
	}
	endpoint.RawQuery = query.Encode()

	status, body, err := r.fetchJSON(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	if status == 401 {
		if !r.authRetried && r.options.Refresh != nil {
			r.authRetried = true
			next, err := r.options.Refresh(ctx)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(next) != "" && next != r.accessToken {
				r.accessToken = next
				return r.loadBoot(ctx)
			}
		}
		return nil, artifactError(errAuth, "Claude rejected this login (HTTP 401). The artifact API needs the claude.ai OAuth token from `claude /login`, not an ANTHROPIC_API_KEY.")
	}
	if status == 403 || status == 404 {
		return nil, artifactError(errForbidden, fmt.Sprintf("This Claude account cannot open that artifact (HTTP %d). The developer running Cursor must already be able to open it on claude.ai. Sharing settings are not changed. Nothing was saved.", status))
	}
	record, ok := body.(map[string]any)
	if status < 200 || status >= 300 || !ok || record == nil {
		return nil, artifactError(errProtocol, fmt.Sprintf("Claude's artifact API returned HTTP %d. This server uses an unofficial API that can change. Nothing was saved.", status))
	}
	version, _ := record["ver"].(string)
	if !versionRE.MatchString(version) {
		return nil, artifactError(errProtocol, "Claude's artifact API returned a version this server does not understand. Nothing was saved.")
	}
	assetToken := ""
	if token, ok := record["assetToken"].(string); ok && token != "" {
		assetToken = token
	}
	var files []manifestEntry
	if _, present := record["files"]; !present {
		if assetToken == "" {
			return nil, artifactError(errProtocol, "Claude's artifact API did not return a file list. Nothing was saved.")
		}
		files, err = r.filesFromHost(ctx, version, assetToken)
		if err != nil {
			return nil, err
		}
	} else {
		normalized, good := normalizeFiles(record["files"])
		if !good {
			return nil, artifactError(errProtocol, "Claude's artifact API returned a file list this server does not understand. Nothing was saved.")
		}
		files = normalized
	}
	if len(files) == 0 {
		return nil, artifactError(errProtocol, "Claude returned no files for this artifact. Nothing was saved.")
	}
	if count, ok := jsonNumber(record["fileCount"]); ok && count != float64(len(files)) {
		return nil, artifactError(errProtocol, "Claude returned an incomplete file list. Nothing was saved.")
	}
	role := ""
	if perm, ok := record["perm"].(map[string]any); ok {
		role, _ = perm["role"].(string)
	}
	mode, _ := record["mode"].(string)
	boot := &bootInfo{
		version:     version,
		allowSource: mode != "external" || role == "writer",
		files:       files,
		assetToken:  assetToken,
	}
	if title, ok := record["title"].(string); ok && strings.TrimSpace(title) != "" {
		boot.title = title
	}
	return boot, nil
}

func (r *reader) filesFromHost(ctx context.Context, version, assetToken string) ([]manifestEntry, error) {
	endpoint, err := contentURL(r.ref.Slug, version, "_files.json", assetToken)
	if err != nil {
		return nil, artifactError(errProtocol, "The artifact file list is unavailable (HTTP 0). Nothing was saved.")
	}
	status, body, err := r.fetchBytes(ctx, endpoint)
	if errors.Is(err, errOverMemory) {
		return nil, artifactError(errTooLarge, fmt.Sprintf("The artifact file list is larger than the %d byte in-memory limit. Nothing was saved.", maxInMemoryBytes))
	}
	if err != nil {
		return nil, err
	}
	if status != 200 || body == nil {
		return nil, artifactError(errProtocol, fmt.Sprintf("The artifact file list is unavailable (HTTP %d). Nothing was saved.", status))
	}
	text, ok := decodeUTF8(body)
	if !ok {
		return nil, artifactError(errProtocol, "The artifact file list is not valid text. Nothing was saved.")
	}
	parsed, err := parseAPIJSON(text)
	if err != nil {
		return nil, artifactError(errProtocol, "The artifact file list is not valid JSON. Nothing was saved.")
	}
	record, ok := parsed.(map[string]any)
	if !ok || record == nil {
		return nil, artifactError(errProtocol, "The artifact file list has an unexpected shape. Nothing was saved.")
	}
	ver, _ := record["ver"].(string)
	narrowed, _ := record["narrowed"].(bool)
	if ver != version || narrowed {
		return nil, artifactError(errProtocol, "The artifact file list is incomplete or for another version. Nothing was saved.")
	}
	files, good := normalizeFiles(record["files"])
	if !good {
		return nil, artifactError(errProtocol, "The artifact file list has an unexpected shape. Nothing was saved.")
	}
	return files, nil
}

func (r *reader) fetchJSON(ctx context.Context, endpoint *url.URL) (int, any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return 0, nil, r.apiNetwork(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.accessToken)
	req.Header.Set("Anthropic-Beta", oauthBeta)
	req.Header.Set("Accept", "application/json, application/vnd.ant.frame-refusal+json")
	req.Header.Set("X-Frame-CP", "go")
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient(r.options.HTTP).Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return 0, nil, r.apiNetwork(err)
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, r.apiNetwork(err)
	}
	if len(text) == 0 {
		return resp.StatusCode, nil, nil
	}
	body, err := parseAPIJSON(string(text))
	if err != nil {
		return resp.StatusCode, nil, nil
	}
	return resp.StatusCode, body, nil
}

func (r *reader) fetchBytes(ctx context.Context, endpoint *url.URL) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return 0, nil, r.contentNetwork(err)
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient(r.options.HTTP).Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return 0, nil, r.contentNetwork(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxInMemoryBytes+1))
	if err != nil {
		return 0, nil, r.contentNetwork(err)
	}
	if int64(len(body)) > maxInMemoryBytes {
		return 0, nil, errOverMemory
	}
	if body == nil {
		body = []byte{}
	}
	return resp.StatusCode, body, nil
}

func (r *reader) readContent(ctx context.Context, endpoint *url.URL, path string) (int, []byte, error) {
	status, body, err := r.fetchBytes(ctx, endpoint)
	if errors.Is(err, errOverMemory) {
		return 0, nil, artifactError(errTooLarge, fmt.Sprintf("%s is larger than the %d byte in-memory limit. It was not written to disk.", dq(path), maxInMemoryBytes))
	}
	return status, body, err
}

func (r *reader) apiNetwork(err error) *ArtifactError {
	return artifactError(errNetwork, "Could not reach Claude's artifact API. "+r.safeError(err)+" Nothing was saved.")
}

func (r *reader) contentNetwork(err error) *ArtifactError {
	return artifactError(errNetwork, "Could not read the artifact file from Claude's content host. "+r.safeError(err)+" Nothing was saved.")
}

func (r *reader) safeError(err error) string {
	message := "unknown network error"
	if err != nil {
		message = err.Error()
	}
	var secrets []string
	if len(r.accessToken) >= 12 {
		secrets = append(secrets, r.accessToken)
	}
	if len(r.ref.ShareKey) >= 12 {
		secrets = append(secrets, r.ref.ShareKey)
	}
	return clip(RedactSecrets(message, secrets), 300)
}

func contentURL(slug, version, path, assetToken string) (*url.URL, error) {
	suffix := "/"
	if path != "" {
		suffix = "/" + path
	}
	endpoint, err := url.Parse("https://" + slug + ".frame.claudeusercontent.com/_f/" + version + suffix)
	if err != nil {
		return nil, err
	}
	query := endpoint.Query()
	query.Set("__frame_t", assetToken)
	endpoint.RawQuery = query.Encode()
	return endpoint, nil
}

func normalizeFiles(value any) ([]manifestEntry, bool) {
	switch files := value.(type) {
	case []any:
		entries := make([]manifestEntry, 0, len(files))
		for _, item := range files {
			entry, ok := oneFile(item, "")
			if !ok {
				return nil, false
			}
			entries = append(entries, entry)
		}
		return dedupeFiles(entries)
	case map[string]any:
		entries := make([]manifestEntry, 0, len(files))
		for path, item := range files {
			entry, ok := oneFile(item, path)
			if !ok {
				return nil, false
			}
			entries = append(entries, entry)
		}
		return dedupeFiles(entries)
	default:
		return nil, false
	}
}

func oneFile(item any, pathFromKey string) (manifestEntry, bool) {
	record, ok := item.(map[string]any)
	if !ok || record == nil {
		return manifestEntry{}, false
	}
	path := pathFromKey
	if declared, isString := record["path"].(string); isString {
		path = declared
	}
	if path == "" {
		return manifestEntry{}, false
	}
	if _, clean := quoteRelativePath(path); !clean {
		return manifestEntry{}, false
	}
	contentType := guessContentType(path, firstString(record["contentType"], record["content_type"]))
	entry := manifestEntry{
		path:        path,
		contentType: contentType,
		ofType:      isJSONObject(record["src"]),
	}
	if size, ok := nonNegNumber(record["size"]); ok {
		entry.size = &size
	}
	if sha, isString := record["sha256"].(string); isString {
		sha = strings.ToLower(sha)
		if !sha256HexRE.MatchString(sha) {
			return manifestEntry{}, false
		}
		entry.sha256 = sha
	}
	return entry, true
}

func firstString(values ...any) string {
	for _, value := range values {
		text, ok := value.(string)
		if ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

func isJSONObject(value any) bool {
	if value == nil {
		return false
	}
	switch value.(type) {
	case map[string]any, []any:
		return true
	default:
		return false
	}
}

func nonNegNumber(value any) (float64, bool) {
	number, ok := jsonNumber(value)
	if !ok || number < 0 {
		return 0, false
	}
	return number, true
}

func dedupeFiles(entries []manifestEntry) ([]manifestEntry, bool) {
	sorted := append([]manifestEntry(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].path < sorted[j].path })
	seen := make(map[string]struct{}, len(sorted))
	for _, entry := range sorted {
		if _, ok := seen[entry.path]; ok {
			return nil, false
		}
		seen[entry.path] = struct{}{}
	}
	return sorted, true
}

func skipEntry(entry manifestEntry, reason string) SkippedFile {
	skipped := SkippedFile{Path: entry.path, Reason: reason, ContentType: entry.contentType}
	if entry.size != nil {
		size := *entry.size
		skipped.Size = &size
	}
	return skipped
}

func tooLargeHint(entry manifestEntry, message string) string {
	overMemory := strings.Contains(message, "in-memory") || (entry.size != nil && *entry.size > float64(maxInMemoryBytes))
	if overMemory {
		return fmt.Sprintf("Above the %d byte in-memory limit, so read_artifact_file cannot page through it.", maxInMemoryBytes)
	}
	return "Call read_artifact_file for this path with offset and limit. offset is the 1-based start line and limit is the maximum number of lines to return."
}

func totalLimitHint() string {
	return "The combined text would pass the response limit. Pass paths or exclude to select fewer files, or call read_artifact_file for this path. A file above the single-response limit needs offset and limit."
}

func responseLimitMessage(path, content string) string {
	lines := countLines(content)
	unit := "lines"
	if lines == 1 {
		unit = "line"
	}
	return fmt.Sprintf("%s is %d bytes (%d %s), above the %d byte limit for a single tool response. Call read_artifact_file again with offset and limit. offset is the 1-based start line and limit is the maximum number of lines to return, for example offset 1 and limit 400. It was not written to disk.", dq(path), len(content), lines, unit, maxTextFileBytes)
}

func intPtr(n int) *int { return &n }

func boolPtr(b bool) *bool { return &b }

// errOverMemory is returned by fetchBytes when a body will not fit in memory.
var errOverMemory = errors.New("response exceeds in-memory limit")

func parseAPIJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("trailing json")
		}
		return nil, err
	}
	return value, nil
}

func formatNumber(n float64) string {
	if n == float64(int64(n)) {
		return fmt.Sprintf("%d", int64(n))
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%f", n), "0"), ".")
}

func dq(s string) string { return `"` + s + `"` }

// roundTripFunc is an http.RoundTripper for tests.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
