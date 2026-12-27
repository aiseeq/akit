package secretmask

import (
	"regexp"
	"strings"
	"sync"
)

// commandValueRE is a name of a secret, alone or with bare names after it as in "auth bearer", and the value after a
// space, a colon or an equals sign.
var commandValueRE = sync.OnceValue(func() *regexp.Regexp {
	const names = `(?:passw(?:or)?d|token|secret|auth|api[-_]?key)`
	return regexp.MustCompile(`(?i)((?:[\w-]*` + names + `[\w-]*|\bbearer)[=: \t]+(?:(?:` + names + `|bearer|basic)[=: \t]+)*)` +
		`(\\?"[^"]*|\\?'[^']*|\S+)`)
})

// commandAuthorRE is the word author and its forms, which have auth in them and name no secret; authorization does.
var commandAuthorRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)author(i[sz])?`)
})

// namesSecret tells whether the names before a value still name a secret when the word author is put aside.
func namesSecret(names string) bool {
	rest := commandAuthorRE().ReplaceAllStringFunc(names, func(word string) string {
		if len(word) > len("author") {
			return word
		}
		return ""
	})
	return len(rest) == len(names) || commandValueRE().MatchString(rest+" value")
}

// commandNameRE is a value that reads as a name as well: what follows it is hidden too.
var commandNameRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)[-_](?:passw(?:or)?d|token|secret|auth|key)$`)
})

// commandKeyRE is a key by its prefix alone, where the mask of a text also asks for a digit.
var commandKeyRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\b(ghp_|gho_|xoxb-|xoxp-|sk[-_]|glpat-)[A-Za-z0-9_-]{16,}`)
})

// commandTailRE is what stands right after a hidden value: Mask ends the value at a sign that a password may have in it.
var commandTailRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(` + regexp.QuoteMeta(maskMarker) + `[^\]]*\])[|&;)}][^\s'"]+`)
})

var commandKeyKinds = map[string]string{
	"ghp_": "github", "gho_": "github", "xoxb-": "slack", "xoxp-": "slack", "sk-": "sk", "sk_": "sk", "glpat-": "gitlab",
}

// MaskCommand is Mask for the command line of a process: it also hides what follows a bare name of a secret, as in
// "tool password hunter2", and keys without a digit. In a text the same words are prose and stay. It hides too much
// rather than too little: "gh auth login" loses its last word. An option after a name is not a value.
func MaskCommand(line string) string {
	m := masking{found: map[string]int{}}
	line = m.mask(line)
	var spans []contextSpan
	for at := 0; ; {
		match := commandValueRE().FindStringSubmatchIndex(line[at:])
		if match == nil {
			break
		}
		names, start, end := line[at+match[2]:at+match[3]], at+match[4], at+match[5]
		at = start
		if !namesSecret(names) {
			continue
		}
		start += len(line[start:end]) - len(strings.TrimLeft(line[start:end], `\'"`))
		end = start + len(strings.TrimRight(line[start:end], `\'")};`))
		if start == end || strings.HasPrefix(line[start:], "--") || strings.HasPrefix(line[start:], maskMarker) {
			continue
		}
		kind := "token"
		if strings.Contains(strings.ToLower(names), "passw") {
			kind = "password"
		}
		spans = append(spans, contextSpan{start, end, kind})
		if !commandNameRE().MatchString(line[start:end]) {
			at = end
		}
	}
	line = replaceSpans(line, spans, &m)
	spans = nil
	for _, match := range commandKeyRE().FindAllStringSubmatchIndex(line, -1) {
		if !withinMaskMarker(line, match[0]) {
			spans = append(spans, contextSpan{match[0], match[1], commandKeyKinds[line[match[2]:match[3]]]})
		}
	}
	return commandTailRE().ReplaceAllString(replaceSpans(line, spans, &m), "$1")
}
