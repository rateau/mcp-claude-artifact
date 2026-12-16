package main

import (
	"fmt"
	"regexp"
	"strings"
)

// pathFilter selects published paths. An empty include list allows every path
// that is not excluded. Patterns are exact paths or globs: * and ? stay inside
// one path segment, and ** crosses segments.
type pathFilter struct {
	include []*regexp.Regexp
	exclude []*regexp.Regexp
}

func newPathFilter(paths, exclude []string) (pathFilter, error) {
	include, err := compilePathPatterns(paths)
	if err != nil {
		return pathFilter{}, err
	}
	excluded, err := compilePathPatterns(exclude)
	if err != nil {
		return pathFilter{}, err
	}
	return pathFilter{include: include, exclude: excluded}, nil
}

func (f pathFilter) allows(path string) bool {
	if len(f.include) > 0 && !matchAny(f.include, path) {
		return false
	}
	return !matchAny(f.exclude, path)
}

func matchAny(patterns []*regexp.Regexp, path string) bool {
	for _, pattern := range patterns {
		if pattern.MatchString(path) {
			return true
		}
	}
	return false
}

func compilePathPatterns(patterns []string) ([]*regexp.Regexp, error) {
	compiled := make([]*regexp.Regexp, len(patterns))
	for i, pattern := range patterns {
		re, err := compilePathPattern(pattern)
		if err != nil {
			return nil, err
		}
		compiled[i] = re
	}
	return compiled, nil
}

func compilePathPattern(pattern string) (*regexp.Regexp, error) {
	if pattern == "" || len(pattern) > 512 || strings.Contains(pattern, `\`) || strings.ContainsRune(pattern, 0) {
		return nil, artifactError(errInvalidRef, fmt.Sprintf("Invalid path pattern %s.", dq(pattern)))
	}
	var b strings.Builder
	b.Grow(len(pattern) + 8)
	b.WriteByte('^')
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				i += 2
				if i < len(pattern) && pattern[i] == '/' {
					i++
					b.WriteString("(?:.*/)?")
					continue
				}
				b.WriteString(".*")
				continue
			}
			b.WriteString("[^/]*")
			i++
		case '?':
			b.WriteString("[^/]")
			i++
		default:
			if isRegexpMeta(pattern[i]) {
				b.WriteByte('\\')
			}
			b.WriteByte(pattern[i])
			i++
		}
	}
	b.WriteByte('$')
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, artifactError(errInvalidRef, fmt.Sprintf("Invalid path pattern %s.", dq(pattern)))
	}
	return re, nil
}

func isRegexpMeta(c byte) bool {
	switch c {
	case '.', '+', '(', ')', '|', '^', '$', '[', ']', '{', '}':
		return true
	default:
		return false
	}
}
