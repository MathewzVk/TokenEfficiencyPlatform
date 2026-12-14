package capture

import "regexp"

// Best-effort redaction of well-known secret formats. It cannot catch everything (custom tokens, passwords in prose,
// secrets split across lines); recordings must still be treated as sensitive. Replacements contain no quotes or
// backslashes, so a redacted JSON document stays valid JSON.
var redactors = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"private_key", regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{"anthropic_key", regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20,}`)},
	{"openai_key", regexp.MustCompile(`sk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{20,}`)},
	{"aws_access_key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"github_token", regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{30,}\b|github_pat_[A-Za-z0-9_]{20,}`)},
	{"slack_token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`)},
	{"google_api_key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	{"bearer_token", regexp.MustCompile(`(?i)\bBearer [A-Za-z0-9._~+/=-]{20,}`)},
}

// Redact replaces known secret patterns and returns the new text and the number of replacements.
func Redact(s string) (string, int) {
	total := 0
	for _, r := range redactors {
		n := 0
		s = r.re.ReplaceAllStringFunc(s, func(string) string { n++; return "[REDACTED:" + r.kind + "]" })
		total += n
	}
	return s, total
}
