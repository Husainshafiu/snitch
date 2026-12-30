package inspect

import "regexp"

const (
	// The end of a possibly quoted name and its separator, as in password=x,
	// "password": "x" and password => 'x'.
	assign = `\\?["']?\s*(?:=>|:=|==?|:)\s*`
	// A quoted value may contain escaped or doubled quotes, or be escaped itself.
	quotedValue = `(?:(?:"(?:\\.|[^"\\\n])*")+|(?:'(?:\\.|[^'\\\n])*')+|\\".*?\\")`
	// Any other value runs to the next space, since punctuation can be part of a
	// password, or to the end of the line after a quote that never closes.
	// Hiding too much is better than too little.
	plainValue = `(?:["'][^\n]*|(?:bearer|basic|digest|token)\s+\S+|\S+)`
	secretName = `(?:[a-z0-9_.-]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|account[_-]?key|private[_-]?key|credential)[a-z0-9_-]*` +
		// "pass" only as a word of its own, not in "bypass" or "compass".
		`|\b(?:[a-z0-9_.-]*[_.-])?pass(?:phrase|code)?)`
)

var secrets = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`), "[redacted]"},
	// Before the patterns that run to the next space, which could otherwise end
	// in the middle of a quoted value.
	{regexp.MustCompile(`(?i)(` + secretName + assign + `)` + quotedValue), "$1[redacted]"},
	// These headers hold several values, so hide the rest of the line.
	{regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization` + assign + `|\b(?:set-)?cookie` + assign + `)(?:"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'|[^\n]+)`), "$1[redacted]"},
	{regexp.MustCompile(`(?i)((?:^|\s)--?` + secretName + `)\s+("[^"]*"|'[^']*'|[^\s-]\S*)`), "$1 [redacted]"},
	{regexp.MustCompile(`((?:^|\s)(?:-u|--user)[ =])(?:"[^"\n]*"|'[^'\n]*'|[^\s:]+:(?:"[^"\n]*"|'[^'\n]*'|\S+))`), "$1[redacted]"},
	// To the last @, because a password can contain one.
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)\S*@`), "$1[redacted]@"},
	// Connection strings allow spaces in a value and end it with a semicolon.
	{regexp.MustCompile(`(?i)(;\s*(?:password|pwd)\s*=)[^;\n]*`), "$1[redacted]"},
	{regexp.MustCompile(`(?i)(` + secretName + assign + `)` + plainValue), "$1[redacted]"},
	// Tokens that are recognizable by themselves.
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]*)*`), "[redacted]"},
	{regexp.MustCompile(`\b(?:gh[opusr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{20,}|xox[a-z]-[A-Za-z0-9-]{10,}|AKIA[A-Z0-9]{16})`), "[redacted]"},
}

var (
	schemeCredential = regexp.MustCompile(`(?i)\b(bearer|basic)\s+([a-z0-9._~+/=-]{8,})`)
	plainWord        = regexp.MustCompile(`^[A-Z]?[a-z]+[.]?$`)
)

// redact is a safety net, not a guarantee. Applications can log secrets in
// forms no pattern recognizes.
func redact(message string) string {
	for _, secret := range secrets {
		message = secret.pattern.ReplaceAllString(message, secret.replacement)
	}
	return schemeCredential.ReplaceAllStringFunc(message, func(match string) string {
		parts := schemeCredential.FindStringSubmatch(match)
		// Keep prose such as "Basic authentication failed".
		if plainWord.MatchString(parts[2]) {
			return match
		}
		return parts[1] + " [redacted]"
	})
}
