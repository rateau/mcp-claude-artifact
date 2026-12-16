package main

import (
	"fmt"
	"strings"
)

// textPage is one line slice of a UTF-8 file.
type textPage struct {
	content    string
	startLine  int
	endLine    int
	totalLines int
	hasMore    bool
}

func splitLines(content string) (lines []string, trailing bool) {
	if content == "" {
		return nil, false
	}
	trailing = strings.HasSuffix(content, "\n")
	lines = strings.Split(content, "\n")
	if trailing {
		lines = lines[:len(lines)-1]
	}
	return lines, trailing
}

func countLines(content string) int {
	lines, _ := splitLines(content)
	return len(lines)
}

func joinPage(lines []string, trailing bool) string {
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
	}
	if trailing {
		b.WriteByte('\n')
	}
	return b.String()
}

// paginateText returns the lines of content starting at the 1-based offset.
// limit 0 means "as many lines as fit". The page never exceeds maxTextFileBytes.
func paginateText(path, content string, offset, limit int) (textPage, error) {
	if offset < 1 {
		return textPage{}, artifactError(errInvalidRef, "offset must be a positive 1-based line number.")
	}
	if limit < 0 {
		return textPage{}, artifactError(errInvalidRef, "limit must be a positive number of lines.")
	}
	lines, trailing := splitLines(content)
	total := len(lines)
	if total == 0 && offset == 1 {
		return textPage{startLine: 1, endLine: 0, totalLines: 0, hasMore: false}, nil
	}
	if offset > total {
		return textPage{}, artifactError(errInvalidRef, fmt.Sprintf("offset %d is past the end of %s (%d lines).", offset, dq(path), total))
	}
	start := offset - 1
	endMax := total
	if limit > 0 && start+limit < endMax {
		endMax = start + limit
	}
	used := 0
	end := start
	for end < endMax {
		add := len(lines[end])
		if end > start {
			add++
		}
		takeTrailing := end+1 < total || trailing
		trail := 0
		if takeTrailing {
			trail = 1
		}
		if int64(used+add+trail) > maxTextFileBytes {
			break
		}
		used += add
		end++
	}
	if end == start {
		return textPage{}, artifactError(errTooLarge, fmt.Sprintf("Line %d of %s is %d bytes, above the %d byte limit for a single tool response. It was not written to disk.", offset, dq(path), len(lines[start]), maxTextFileBytes))
	}
	pageTrailing := end < total || trailing
	text := joinPage(lines[start:end], pageTrailing)
	if int64(len(text)) > maxTextFileBytes {
		return textPage{}, artifactError(errTooLarge, fmt.Sprintf("The requested lines of %s do not fit in %d bytes. Use a smaller limit. It was not written to disk.", dq(path), maxTextFileBytes))
	}
	return textPage{
		content:    text,
		startLine:  offset,
		endLine:    end,
		totalLines: total,
		hasMore:    end < total,
	}, nil
}
