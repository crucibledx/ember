package problems

import (
	"regexp"
	"strings"
)

// Redacted replaces a credential or email address found in a report's text.
const Redacted = "[redacted]"

// secrets are the credential shapes the report writer already rejects, plus email addresses. Writers are expected to
// keep both out, so this is a second line of defence before a report leaves the machine. A private key is replaced
// through its END marker, or to the end of the text when that is missing, so no key material is left.
var secrets = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(gh[pousr]_[a-z0-9]{20,}|github_pat_[a-z0-9_]{20,}|xox[abeprs]-[a-z0-9-]{10,}|sk-[a-z0-9_-]{20,}|akia[0-9a-z]{16})`),
	regexp.MustCompile(`(?is)-----begin [a-z ]*private key.*?(?:-----end [a-z ]*private key-----|$)`),
	regexp.MustCompile(`(?i)\bbearer [a-z0-9._~+/=-]{16,}`),
	regexp.MustCompile(`(?i)hooks\.slack\.com/services/\S*`),
	regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,}`),
}

// keyValue is `token=…` and the like. RE2 has no lookahead, so the value's digit is checked in code, as the writer
// does: "token: expired" is prose, a long value with a digit is a credential.
var keyValue = regexp.MustCompile(`(?i)(secret|token|password|passwd|api[_-]?key)["']?\s*[=:]\s*["']?([^\s"']{16,})`)

// Redact replaces credentials and email addresses in the report's text fields and returns how many it replaced.
func (r *Report) Redact() int {
	n := 0
	for _, field := range []*string{&r.Name, &r.Summary, &r.Fix, &r.Link} {
		var count int
		*field, count = redact(*field)
		n += count
	}
	return n
}

func redact(value string) (string, int) {
	n := 0
	for _, pattern := range secrets {
		value = pattern.ReplaceAllStringFunc(value, func(string) string {
			n++
			return Redacted
		})
	}
	value = keyValue.ReplaceAllStringFunc(value, func(match string) string {
		parts := keyValue.FindStringSubmatch(match)
		if !strings.ContainsAny(parts[2], "0123456789") {
			return match
		}
		n++
		return strings.TrimSuffix(match, parts[2]) + Redacted
	})
	return value, n
}
