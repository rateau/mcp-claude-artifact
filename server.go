package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

type serverOptions struct {
	Load      LoadOptions
	HTTP      *http.Client
	APIOrigin string
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolDesc struct {
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

var protocolDateRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func runStdio(in io.Reader, out io.Writer, opts serverOptions) error {
	if opts.HTTP == nil {
		opts.HTTP = productionClient
	}
	if opts.Load.HTTP == nil {
		opts.Load.HTTP = opts.HTTP
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	writer := bufio.NewWriter(out)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := handleRPC(line, writer, opts); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func handleRPC(line []byte, out *bufio.Writer, opts serverOptions) error {
	var req rpcRequest
	dec := json.NewDecoder(bytes.NewReader(line))
	if err := dec.Decode(&req); err != nil || req.Method == "" && len(req.ID) == 0 {
		if err != nil {
			return writeMsg(out, rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "Parse error"},
			})
		}
	}
	if isNotification(req.ID) {
		return nil
	}
	switch req.Method {
	case "initialize":
		return writeMsg(out, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: initializeResult(req.Params)})
	case "ping":
		return writeMsg(out, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	case "tools/list":
		return writeMsg(out, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": toolDefinitions()}})
	case "tools/call":
		result := callTool(req.Params, opts)
		return writeMsg(out, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
	default:
		if req.Method == "" {
			return writeMsg(out, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32600, Message: "Invalid Request"},
			})
		}
		return writeMsg(out, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "Method not found"},
		})
	}
}

func isNotification(id json.RawMessage) bool {
	return len(bytes.TrimSpace(id)) == 0 || string(id) == "null"
}

func initializeResult(params json.RawMessage) map[string]any {
	var body struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &body)
	return map[string]any{
		"protocolVersion": negotiateProtocol(body.ProtocolVersion),
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    serverName,
			"version": serverVersion,
		},
	}
}

func negotiateProtocol(client string) string {
	switch client {
	case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
		return client
	}
	if protocolDateRE.MatchString(client) {
		return client
	}
	return "2025-06-18"
}

func toolDefinitions() []toolDesc {
	one := 1
	artifact := schemaProperty{
		Type:        "string",
		MinLength:   &one,
		Description: "Claude artifact URL or id. Accepts https://claude.ai/artifact/<id>, https://claude.ai/code/artifact/<uuid>, a bare UUID, or a 22-character id. A #artboard-... fragment is ignored.",
	}
	path := schemaProperty{
		Type:        "string",
		MinLength:   &one,
		Description: "Published path inside the artifact, for example project/canvas.json.",
	}
	include := schemaProperty{
		Type:        "boolean",
		Description: "When true, also return text files that belong to the artifact type (the editor shell). Default false.",
	}
	offset := schemaProperty{
		Type:        "integer",
		Minimum:     &one,
		Description: "1-based line to start at. Defaults to 1. Pass offset or limit to page a file that is too large for one response.",
	}
	limit := schemaProperty{
		Type:        "integer",
		Minimum:     &one,
		Description: "Maximum number of lines to return, starting at offset. A page stays within the single-response byte limit.",
	}
	paths := schemaProperty{
		Type:        "array",
		Description: "Exact paths or glob patterns to include, for example project/canvas.json, project/*.dc.html, or **/*.css. Omit to consider every file.",
		Items:       &schemaProperty{Type: "string", MinLength: &one},
	}
	exclude := schemaProperty{
		Type:        "array",
		Description: "Glob patterns to leave out, for example **/*.png or vendor/**. Applied after paths.",
		Items:       &schemaProperty{Type: "string", MinLength: &one},
	}
	return []toolDesc{
		{
			Name:        "list_artifact_files",
			Title:       "List Claude artifact files",
			Description: "List the source files of a Claude artifact the signed-in developer can already open. Returns paths, sizes, content types, sha256, and whether each file is text or a binary asset. Design artifacts usually include project/canvas.json and project/*.dc.html artboards. Files marked ofType belong to Claude's editor shell, not the design. Does not write a zip, a temp file, or anything into the repository. Binary bytes are not returned.",
			InputSchema: objectSchema(map[string]schemaProperty{"artifact": artifact}, []string{"artifact"}),
		},
		{
			Name:        "read_artifact_file",
			Title:       "Read one Claude artifact file",
			Description: fmt.Sprintf("Return the UTF-8 source of one file in a Claude artifact, inside this tool response. Use a path from list_artifact_files, such as project/canvas.json or project/Main.dc.html. A file larger than %d bytes is not returned whole: call again with offset (1-based start line) and limit (maximum lines). Each response stays within %d bytes. Files up to %d bytes are read in memory so the full sha256 can be checked, and are never written to disk. Binary assets (images, fonts, video, PDF) are refused and are not written to disk.", maxTextFileBytes, maxTextFileBytes, maxInMemoryBytes),
			InputSchema: objectSchema(map[string]schemaProperty{
				"artifact": artifact,
				"path":     path,
				"offset":   offset,
				"limit":    limit,
			}, []string{"artifact", "path"}),
		},
		{
			Name:        "read_artifact_sources",
			Title:       "Read Claude artifact text sources",
			Description: fmt.Sprintf("Return the text source of the artifact's own files in this tool response. For a Design artifact that is project/canvas.json plus the project/*.dc.html artboards. Type-owned editor files such as index.html are omitted unless includeTypeFiles is true. Pass paths (exact paths or globs) and exclude (globs) to fetch only the files you need. Binary assets are listed under skipped and are not inlined. At most %d bytes per file and %d bytes in total. A skipped file with reason too_large can be read with read_artifact_file using offset and limit. Use this when the user pastes a Claude artifact link and asks for the design source or to implement the design in the current repository. This tool does not modify the repository. Implementing the design is a later edit in the project, using the source returned here.", maxTextFileBytes, maxTextTotalBytes),
			InputSchema: objectSchema(map[string]schemaProperty{
				"artifact":         artifact,
				"includeTypeFiles": include,
				"paths":            paths,
				"exclude":          exclude,
			}, []string{"artifact"}),
		},
	}
}

type schemaProperty struct {
	Type        string          `json:"type"`
	MinLength   *int            `json:"minLength,omitempty"`
	Minimum     *int            `json:"minimum,omitempty"`
	Description string          `json:"description,omitempty"`
	Items       *schemaProperty `json:"items,omitempty"`
}

type objectSchemaDoc struct {
	Type                 string                    `json:"type"`
	Properties           map[string]schemaProperty `json:"properties"`
	Required             []string                  `json:"required,omitempty"`
	AdditionalProperties bool                      `json:"additionalProperties"`
}

func objectSchema(properties map[string]schemaProperty, required []string) json.RawMessage {
	raw, err := json.Marshal(objectSchemaDoc{
		Type:                 "object",
		Properties:           properties,
		Required:             required,
		AdditionalProperties: false,
	})
	if err != nil {
		return json.RawMessage(`{"type":"object"}`)
	}
	return raw
}

type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func callTool(params json.RawMessage, opts serverOptions) toolResult {
	var call callParams
	if len(bytes.TrimSpace(params)) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &call); err != nil {
			return errorResult("Invalid arguments.")
		}
	}
	args, errText := argumentMap(call.Arguments)
	if errText != "" {
		return errorResult(errText)
	}
	var value any
	var err error
	switch call.Name {
	case "list_artifact_files":
		artifact, ok := requireArgString(args, "artifact")
		if !ok {
			return errorResult("Invalid arguments: artifact must be a non-empty string.")
		}
		client, authErr := openClient(opts)
		if authErr != nil {
			text, _ := toolPayload(nil, authErr)
			return errorResult(text)
		}
		value, err = ListArtifactFiles(artifact, client)
	case "read_artifact_file":
		artifact, ok := requireArgString(args, "artifact")
		path, pathOK := requireArgString(args, "path")
		if !ok || !pathOK {
			return errorResult("Invalid arguments: artifact and path must be non-empty strings.")
		}
		query := FileQuery{Path: path}
		offset, offsetSet, offsetErr := optionalPositiveInt(args, "offset")
		if offsetErr != "" {
			return errorResult(offsetErr)
		}
		limit, limitSet, limitErr := optionalPositiveInt(args, "limit")
		if limitErr != "" {
			return errorResult(limitErr)
		}
		if offsetSet {
			query.Offset = offset
			query.Paginate = true
		}
		if limitSet {
			query.Limit = limit
			query.Paginate = true
		}
		client, authErr := openClient(opts)
		if authErr != nil {
			text, _ := toolPayload(nil, authErr)
			return errorResult(text)
		}
		value, err = ReadArtifactFile(artifact, query, client)
	case "read_artifact_sources":
		artifact, ok := requireArgString(args, "artifact")
		if !ok {
			return errorResult("Invalid arguments: artifact must be a non-empty string.")
		}
		include, includeErr := optionalBool(args, "includeTypeFiles")
		if includeErr != "" {
			return errorResult(includeErr)
		}
		paths, pathsErr := optionalStringList(args, "paths")
		if pathsErr != "" {
			return errorResult(pathsErr)
		}
		exclude, excludeErr := optionalStringList(args, "exclude")
		if excludeErr != "" {
			return errorResult(excludeErr)
		}
		if _, filterErr := newPathFilter(paths, exclude); filterErr != nil {
			text, _ := toolPayload(nil, filterErr)
			return errorResult(text)
		}
		client, authErr := openClient(opts)
		if authErr != nil {
			text, _ := toolPayload(nil, authErr)
			return errorResult(text)
		}
		value, err = ReadArtifactSources(artifact, SourcesQuery{
			IncludeTypeFiles: include,
			Paths:            paths,
			Exclude:          exclude,
		}, client)
	default:
		return errorResult(fmt.Sprintf("Unknown tool %s.", dq(call.Name)))
	}
	text, isError := toolPayload(value, err)
	return toolResult{Content: []toolContent{{Type: "text", Text: text}}, IsError: isError}
}

func openClient(opts serverOptions) (ClientOptions, error) {
	session, err := ResolveClaudeSession(opts.Load)
	if err != nil {
		return ClientOptions{}, err
	}
	return ClientOptions{
		Token:     session.AccessToken,
		Refresh:   session.Refresh,
		HTTP:      opts.HTTP,
		APIOrigin: opts.APIOrigin,
	}, nil
}

func argumentMap(raw json.RawMessage) (map[string]any, string) {
	if len(bytes.TrimSpace(raw)) == 0 || string(raw) == "null" {
		return map[string]any{}, ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, "Invalid arguments."
	}
	args, ok := value.(map[string]any)
	if !ok || args == nil {
		return nil, "Invalid arguments."
	}
	return args, ""
}

func requireArgString(args map[string]any, key string) (string, bool) {
	value, ok := args[key].(string)
	if !ok || value == "" {
		return "", false
	}
	return value, true
}

func optionalPositiveInt(args map[string]any, key string) (int, bool, string) {
	value, ok := args[key]
	if !ok || value == nil {
		return 0, false, ""
	}
	n, ok := positiveInt(value)
	if !ok {
		return 0, false, fmt.Sprintf("Invalid arguments: %s must be a positive integer.", key)
	}
	return n, true, ""
}

func positiveInt(value any) (int, bool) {
	const maxArg = 20_000_000
	switch n := value.(type) {
	case json.Number:
		i, err := n.Int64()
		if err != nil || i < 1 || i > maxArg {
			return 0, false
		}
		return int(i), true
	case float64:
		if n != float64(int64(n)) || n < 1 || n > maxArg {
			return 0, false
		}
		return int(n), true
	case int:
		if n < 1 || n > maxArg {
			return 0, false
		}
		return n, true
	case int64:
		if n < 1 || n > maxArg {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

func optionalStringList(args map[string]any, key string) ([]string, string) {
	value, ok := args[key]
	if !ok || value == nil {
		return nil, ""
	}
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Sprintf("Invalid arguments: %s must be an array of strings.", key)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return nil, fmt.Sprintf("Invalid arguments: %s must be an array of non-empty strings.", key)
		}
		out = append(out, text)
	}
	return out, ""
}

func optionalBool(args map[string]any, key string) (bool, string) {
	value, ok := args[key]
	if !ok || value == nil {
		return false, ""
	}
	flag, ok := value.(bool)
	if !ok {
		return false, "Invalid arguments: includeTypeFiles must be a boolean."
	}
	return flag, ""
}

func toolPayload(value any, err error) (string, bool) {
	if err == nil {
		text, mErr := marshalIndentNoHTML(value)
		if mErr != nil {
			return unexpectedMessage(mErr), true
		}
		return text, false
	}
	var ae *ArtifactError
	if errors.As(err, &ae) {
		return RedactSecrets(ae.Message, nil), true
	}
	return unexpectedMessage(err), true
}

func unexpectedMessage(err error) string {
	msg := "unknown error"
	if err != nil {
		msg = err.Error()
	}
	return clip(RedactSecrets("Unexpected error while reading the artifact. No files were written. "+msg, nil), 500)
}

func errorResult(message string) toolResult {
	return toolResult{
		Content: []toolContent{{Type: "text", Text: message}},
		IsError: true,
	}
}

func writeMsg(out *bufio.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	if _, err := out.Write(buf.Bytes()); err != nil {
		return err
	}
	return out.Flush()
}
