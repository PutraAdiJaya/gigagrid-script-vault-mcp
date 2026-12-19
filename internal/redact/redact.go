package redact

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

const Mask = "***"

var commonPatterns = []*regexp.Regexp{
	// PEM private keys (multiline)
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	// Authorization Bearer tokens
	regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9\-._~+/]+=*`),
	// GitHub tokens
	regexp.MustCompile(`\b(ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|gho_[A-Za-z0-9]{20,}|ghu_[A-Za-z0-9]{20,}|ghs_[A-Za-z0-9]{20,})\b`),
	// AWS Access Key IDs
	regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
	// OpenAI / Anthropic / Stripe-like keys
	regexp.MustCompile(`\b(sk-[A-Za-z0-9_\-]{20,}|sk-ant-[A-Za-z0-9_\-]{20,})\b`),
	// Slack tokens
	regexp.MustCompile(`\b(xox[baprs]-[A-Za-z0-9\-]{10,})\b`),
	// Generic key=value secret assignments
	regexp.MustCompile(`(?i)((?:password|passwd|pwd|secret|api_key|apikey|access_token|auth_token|private_key|client_secret)\s*[:=]\s*["']?)([^\s"'&;,]{4,})(["']?)`),
}

type Redactor struct {
	literals []string
}

func New(secretValues []string) *Redactor {
	seen := make(map[string]struct{})
	var lits []string
	add := func(s string) {
		if len(s) < 3 {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		lits = append(lits, s)
	}
	for _, v := range secretValues {
		if v == "" {
			continue
		}
		add(v)
		add(base64.StdEncoding.EncodeToString([]byte(v)))
		add(base64.RawStdEncoding.EncodeToString([]byte(v)))
		add(base64.URLEncoding.EncodeToString([]byte(v)))
		add(url.QueryEscape(v))
		add(url.PathEscape(v))
	}
	// Replace longest literals first to avoid partial masking leaks.
	sort.Slice(lits, func(i, j int) bool { return len(lits[i]) > len(lits[j]) })
	return &Redactor{literals: lits}
}

func (r *Redactor) Redact(s string) string {
	if s == "" {
		return s
	}
	out := s
	for _, lit := range r.literals {
		out = strings.ReplaceAll(out, lit, Mask)
	}
	// Apply common secret patterns
	out = commonPatterns[0].ReplaceAllString(out, Mask)
	out = commonPatterns[1].ReplaceAllString(out, "$1"+Mask)
	for i := 2; i <= 5; i++ {
		out = commonPatterns[i].ReplaceAllString(out, Mask)
	}
	out = commonPatterns[6].ReplaceAllString(out, "$1"+Mask+"$3")
	return out
}

func (r *Redactor) RedactMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return map[string]any{}
	}
	res := make(map[string]any, len(m))
	for k, v := range m {
		kl := strings.ToLower(k)
		if strings.Contains(kl, "secret") || strings.Contains(kl, "password") ||
			strings.Contains(kl, "token") || strings.Contains(kl, "key") {
			res[k] = Mask
			continue
		}
		switch val := v.(type) {
		case string:
			res[k] = r.Redact(val)
		default:
			res[k] = v
		}
	}
	return res
}
