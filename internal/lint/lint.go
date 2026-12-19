package lint

import (
	"fmt"
	"regexp"
	"strings"
)

type Result struct {
	Blocked  []string
	Warnings []string
}

var secretBlockPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"GitHub token", regexp.MustCompile(`\b(ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|gho_[A-Za-z0-9]{20,})\b`)},
	{"AWS Access Key", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"API key (sk-)", regexp.MustCompile(`\b(sk-[A-Za-z0-9_\-]{20,}|sk-ant-[A-Za-z0-9_\-]{20,})\b`)},
	{"Slack token", regexp.MustCompile(`\b(xox[baprs]-[A-Za-z0-9\-]{10,})\b`)},
	{"PEM private key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)},
	{"Bearer token", regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9\-._~+/]{16,}=*`)},
	{"secret assignment", regexp.MustCompile(`(?i)\b(?:API_KEY|APIKEY|SECRET_KEY|ACCESS_TOKEN|AUTH_TOKEN|PRIVATE_KEY|PASSWORD|PASSWD|CLIENT_SECRET|DB_PASSWORD)\s*[:=]\s*["']?([^"'\s\$%]{8,})["']?`)},
}

var (
	pipeToShellRe    = regexp.MustCompile(`(?i)(curl|wget|irm|iwr|Invoke-RestMethod|Invoke-WebRequest)\b[^\n|]*\|\s*(sudo\s+)?(bash|sh|zsh|pwsh|powershell|iex|Invoke-Expression)\b`)
	rmRootOrVarRe    = regexp.MustCompile(`(?i)\brm\s+(-[a-zA-Z]*r[a-zA-Z]*f[a-zA-Z]*|-[a-zA-Z]*f[a-zA-Z]*r[a-zA-Z]*|-r\s+-f|-f\s+-r|--recursive\s+--force)\s+(/(\s|$)|"\$|\$)`)
	machineAbsPathRe = regexp.MustCompile(`(?i)(/Users/[^/\s"']+|/home/[^/\s"']+|[A-Za-z]:\\Users\\[^\\\s"']+)`)
	unquotedSVArgRe  = regexp.MustCompile(`(^|[^"'])(\$\{?SV_ARG_[A-Za-z0-9_]+\}?)`)
)

var (
	hardURLRe    = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>)]+`)
	hardWinPath  = regexp.MustCompile(`\b[A-Za-z]:[\\/][^\s"'<>]+`)
	hardUnixPath = regexp.MustCompile(`(^|\s|["'=])(?:~|\.{1,2})?/[A-Za-z0-9._~-][^\s"'<>]*`)
	hardNumberRe = regexp.MustCompile(`(^|[\s=:(,])(?:\d{2,}|\d+\.\d+)\b`)
)

// ParamHint returns a warning when a script declares no params yet embeds values
// that typically vary between uses (URLs, paths, numbers). The goal is to steer
// authors toward one parameterized script instead of many near-copies.
func ParamHint(code string, declaredParams int) []string {
	if declaredParams > 0 {
		return nil
	}
	var kinds []string
	if hardURLRe.MatchString(code) {
		kinds = append(kinds, "URL")
	}
	if hardWinPath.MatchString(code) || hardUnixPath.MatchString(code) {
		kinds = append(kinds, "path")
	}
	if hardNumberRe.MatchString(code) {
		kinds = append(kinds, "number")
	}
	if len(kinds) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(
		"no params declared but code has hardcoded %s; put values that vary in params (with default) and read them via SV_ARG_<name> so one script serves every variant",
		strings.Join(kinds, "/"))}
}

// MaxDescriptionHint is the length above which a script description is flagged.
// The description is returned with every sv_search hit, so it is paid for in
// tokens on each search; one short "what it does + when to use it" sentence is
// enough.
const MaxDescriptionHint = 120

// DescriptionHint warns when a description is longer than MaxDescriptionHint.
func DescriptionHint(description string) []string {
	if n := len([]rune(description)); n > MaxDescriptionHint {
		return []string{fmt.Sprintf(
			"description is %d chars; it is returned with every sv_search hit, so keep it to one sentence (about %d chars or less): what it does + when to use it",
			n, MaxDescriptionHint)}
	}
	return nil
}

func Check(code, runtime string) Result {
	var res Result
	for _, sp := range secretBlockPatterns {
		if sp.re.MatchString(code) {
			res.Blocked = append(res.Blocked, fmt.Sprintf("detected hardcoded %s; use declared secrets instead", sp.name))
		}
	}

	if pipeToShellRe.MatchString(code) {
		res.Warnings = append(res.Warnings, "command pipes downloaded content into a shell")
	}
	if rmRootOrVarRe.MatchString(code) {
		res.Warnings = append(res.Warnings, "recursive force-delete targets root or an unguarded variable")
	}
	if machineAbsPathRe.MatchString(code) {
		res.Warnings = append(res.Warnings, "contains machine-specific user path; consider extracting a path parameter")
	}
	rt := strings.ToLower(strings.TrimSpace(runtime))
	if rt == "bash" || rt == "sh" {
		for _, line := range strings.Split(code, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			if unquotedSVArgRe.MatchString(line) {
				res.Warnings = append(res.Warnings, "unquoted $SV_ARG_ variable in shell script; wrap in double quotes to prevent word splitting")
				break
			}
		}
	}
	return res
}
