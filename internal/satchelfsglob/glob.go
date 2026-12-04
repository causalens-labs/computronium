// Package satchelfsglob compiles satchelfs name-rule patterns, shared by the node and the mount.
package satchelfsglob

import (
	"fmt"
	"regexp"
	"strings"
)

// Regexp compiles a name rule: * and ? stay inside a segment, ** crosses segments, and a trailing /** also matches the directory itself.
func Regexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch {
		case strings.HasPrefix(pattern[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(pattern[i:], "/**") && i+3 == len(pattern):
			b.WriteString("(?:/.*)?")
			i += 2
		case strings.HasPrefix(pattern[i:], "**"):
			b.WriteString(".*")
			i++
		case pattern[i] == '*':
			b.WriteString("[^/]*")
		case pattern[i] == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("compile pattern: %w", err)
	}
	return re, nil
}

// Matches reports whether path matches any pattern.
func Matches(patterns []string, path string) (string, bool) {
	for _, p := range patterns {
		if re, err := Regexp(p); err == nil && re.MatchString(path) {
			return p, true
		}
	}
	return "", false
}
