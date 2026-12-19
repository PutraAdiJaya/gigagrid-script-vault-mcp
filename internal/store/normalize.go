package store

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// minNormalizedLen is the shortest normalized body worth comparing. Very short
// commands ("ls -la") look alike without being the same script.
const minNormalizedLen = 24

var (
	reNormComment  = regexp.MustCompile(`(?m)^[ \t]*(?:#|//|--|::|REM\b).*$`)
	reNormURL      = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>)]+`)
	reNormDQ       = regexp.MustCompile(`"(?:\\.|[^"\\])*"`)
	reNormSQ       = regexp.MustCompile(`'[^']*'`)
	reNormWinPath  = regexp.MustCompile(`\b[A-Za-z]:[\\/][^\s"'<>]*`)
	reNormUnixPath = regexp.MustCompile(`(^|\s)(?:~|\.{1,2})?/[^\s"'<>]+`)
	reNormNumber   = regexp.MustCompile(`\b\d+(?:\.\d+)?\b`)
	reNormSpace    = regexp.MustCompile(`\s+`)
)

// NormalizeCode masks the values that usually differ between near-identical
// scripts (URLs, quoted strings, paths, numbers) and drops comments and
// whitespace differences, so two scripts that only differ in such literals
// normalize to the same text.
func NormalizeCode(code string) string {
	s := strings.ReplaceAll(code, "\r\n", "\n")
	s = reNormComment.ReplaceAllString(s, "")
	s = reNormURL.ReplaceAllString(s, "<u>")
	s = reNormDQ.ReplaceAllString(s, `"<s>"`)
	s = reNormSQ.ReplaceAllString(s, `'<s>'`)
	s = reNormWinPath.ReplaceAllString(s, "<p>")
	s = reNormUnixPath.ReplaceAllString(s, "${1}<p>")
	s = reNormNumber.ReplaceAllString(s, "<n>")
	return strings.TrimSpace(reNormSpace.ReplaceAllString(s, " "))
}

// NormalizedHash returns the hash of NormalizeCode(code). ok is false when the
// normalized body is too short to compare meaningfully.
func NormalizedHash(code string) (hash string, ok bool) {
	n := NormalizeCode(code)
	if len(n) < minNormalizedLen {
		return "", false
	}
	sum := sha256.Sum256([]byte(n))
	return hex.EncodeToString(sum[:]), true
}
