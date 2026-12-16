package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestReadmeAndConfig(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(readme)
	for _, name := range []string{"list_artifact_files", "read_artifact_file", "read_artifact_sources"} {
		if !strings.Contains(text, name) {
			t.Fatal("missing", name)
		}
	}
	for _, needle := range []string{
		"claude.ai/artifact",
		"claude.ai/code/artifact",
		"#artboard",
		"CLAUDE_CODE_OAUTH_TOKEN",
		"Claude Code-credentials",
		".credentials.json",
		"ANTHROPIC_API_KEY",
		"claude auth login",
		"mcp-claude-artifact login",
		"go install github.com/rateau/mcp-claude-artifact@latest",
		"go build -o mcp-claude-artifact .",
		".cursor/mcp.json",
		"mcp-claude-artifact",
		"/tmp",
		"never written to disk",
		"1 MB",
		"4 MB",
		"16 MB",
		"GitHub Releases",
		"checksums.txt",
		"offset",
		"limit",
		"paths",
		"exclude",
	} {
		if !strings.Contains(text, needle) {
			t.Fatal("readme missing", needle)
		}
	}
	if maxTextFileBytes != 1_048_576 || maxTextTotalBytes != 4_194_304 || maxInMemoryBytes != 16*1024*1024 {
		t.Fatal(maxTextFileBytes, maxTextTotalBytes, maxInMemoryBytes)
	}
	banned := regexp.MustCompile(`/Users/|sk-` + `ant-|Node\.js|npm run build|dist/index\.js`)
	if banned.Match(readme) {
		t.Fatal("readme has obsolete or personal text")
	}

	project, err := os.ReadFile(".cursor/mcp.json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(project), "${workspaceFolder}") || !strings.Contains(string(project), "mcp-claude-artifact") {
		t.Fatal(string(project))
	}
	if regexp.MustCompile(`node|dist/index\.js|ABSOLUTE|/Users/`).Match(project) {
		t.Fatal(string(project))
	}
	user, err := os.ReadFile("examples/cursor-user-mcp.json")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\$\{env:HOME\}/go/bin/mcp-claude-artifact`).Match(user) {
		t.Fatal(string(user))
	}
	windows, err := os.ReadFile("examples/cursor-user-mcp.windows.json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(windows), "${env:USERPROFILE}") || !strings.Contains(string(windows), "mcp-claude-artifact.exe") {
		t.Fatal(string(windows))
	}
}

func TestWorkflows(t *testing.T) {
	ci, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	ciText := string(ci)
	for _, needle := range []string{
		"branches:",
		"main",
		"pull_request:",
		"go vet ./...",
		"go test -race ./...",
	} {
		if !strings.Contains(ciText, needle) {
			t.Fatal("ci missing", needle)
		}
	}

	release, err := os.ReadFile(".github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(release)
	for _, needle := range []string{
		`tags:`,
		`"v*"`,
		"workflow_dispatch:",
		"contents: write",
		`CGO_ENABLED: "0"`,
		"checksums.txt",
		"gh release create",
		"darwin arm64",
		"darwin amd64",
		"linux amd64",
		"linux arm64",
		"windows amd64",
		".tar.gz",
		".zip",
	} {
		if !strings.Contains(text, needle) {
			t.Fatal("release missing", needle)
		}
	}
}

func TestSourceDoesNotArchiveOrUseTemp(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var writers []string
	var combined strings.Builder
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		combined.Write(raw)
		if regexp.MustCompile(`os\.WriteFile|os\.Create\(|os\.OpenFile|os\.CreateTemp|os\.MkdirTemp`).Match(raw) {
			writers = append(writers, name)
		}
	}
	if strings.Join(writers, ",") != "auth.go" {
		t.Fatal(writers)
	}
	if regexp.MustCompile(`unzip|adm-zip|extract-zip|/tmp`).MatchString(combined.String()) {
		t.Fatal("artifact bytes would be written or unpacked")
	}
	for _, gone := range []string{"package.json", "package-lock.json", "tsconfig.json", "tsconfig.test.json", "src", "tests"} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatal("obsolete node path still present:", gone)
		}
	}
}

func TestNoPersonalInfo(t *testing.T) {
	email := regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	secret := regexp.MustCompile(`sk-` + `ant-|BEGIN (RSA |OPENSSH )?PRIVATE KEY`)
	err := filepath.WalkDir(".", func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if secret.Match(raw) || hasPersonalEmail(email, raw) {
			t.Errorf("personal or secret material in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func hasPersonalEmail(email *regexp.Regexp, raw []byte) bool {
	for _, loc := range email.FindAllIndex(raw, -1) {
		if loc[0] > 0 && raw[loc[0]-1] == ':' {
			continue
		}
		return true
	}
	return false
}
