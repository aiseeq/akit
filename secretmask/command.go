package secretmask

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

// commandValueRE is a name of a secret with its value after a space, a colon or an equals sign.
var commandValueRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b(password|passwd|token|secret|auth|api[-_]?key|auth_token|bearer)(?:[ \t]*[:=][ \t]*|[ \t]+)([^\s'";|&]+)`)
})

// commandKeyRE is a key by its prefix alone, where the mask of a text also asks for a digit.
var commandKeyRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\b(ghp_|gho_|xoxb-|xoxp-|sk[-_]|glpat-)[A-Za-z0-9_-]{16,}`)
})

var commandKeyKinds = map[string]string{
	"ghp_": "github", "gho_": "github", "xoxb-": "slack", "xoxp-": "slack", "sk-": "sk", "sk_": "sk", "glpat-": "gitlab",
}

// MaskCommand is Mask for the command line of a process: it also hides what follows a bare name of a secret, as in
// "tool password hunter2", and keys without a digit. In a text the same words are prose and stay. It hides too much
// rather than too little: "gh auth login" loses its last word.
func MaskCommand(line string) string {
	m := masking{found: map[string]int{}}
	line = m.mask(line)
	var spans []contextSpan
	for _, match := range commandValueRE().FindAllStringSubmatchIndex(line, -1) {
		name, start, end := strings.ToLower(line[match[2]:match[3]]), match[4], match[5]
		if withinMaskMarker(line, start) || !commandValue(line[:match[0]], name, line[start:end]) {
			continue
		}
		kind := "token"
		if strings.HasPrefix(name, "passw") {
			kind = "password"
		}
		spans = append(spans, contextSpan{start, end, kind})
	}
	line = replaceSpans(line, spans, &m)
	spans = nil
	for _, match := range commandKeyRE().FindAllStringSubmatchIndex(line, -1) {
		if !withinMaskMarker(line, match[0]) {
			spans = append(spans, contextSpan{match[0], match[1], commandKeyKinds[line[match[2]:match[3]]]})
		}
	}
	return replaceSpans(line, spans, &m)
}

// commandValue reports whether the word after a name of a secret may be its value: not an option, not another such
// name, and not what "secret" is followed by in commands that name secrets without showing them.
func commandValue(before, name, value string) bool {
	value = strings.ToLower(value)
	if strings.HasPrefix(value, "--") || slices.Contains([]string{"password", "passwd", "token", "secret", "auth", "bearer"}, value) {
		return false
	}
	return name != "secret" || value != "add" && !strings.HasSuffix(strings.ToLower(before), "kubectl get ")
}
