package secretmask

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Kind is one kind of key known by its shape. The caller chooses how precise to
// be, from the strictest:
//   - Exact, for a refusal (a commit, a push): ordinary text with the same
//     prefix is not a match, a key written in an unusual way can be missed;
//   - Loose, for a caller that judges a match by its place;
//   - Mask, for output: it hides whatever may be a key, ordinary names among
//     them, and has no pattern to export. It does not know every kind of the
//     table (see the package comment).
//
// A match can take in the quotes or the character around the key.
type Kind struct {
	// Name is stable: callers may store it and compare with it. The markers of
	// Mask have older names: sk_live for stripe, sk for anthropic and openai.
	Name string
	// Needles are texts one of which stands in every match of Exact and Loose, in
	// this case of letters: a text without them needs no pattern.
	Needles []string
	// Exact wants quotes round a key whose prefix is common in ordinary text or
	// code. A long quoted name in snake_case still passes for a resend key.
	Exact *regexp.Regexp
	// Loose is Exact without the quotes, and for jwt without the least length of
	// its parts: a long name such as re_render_the_whole_page is a match. For a
	// kind that Exact finds without quotes the two are the same.
	Loose *regexp.Regexp
}

// Kinds returns the table of the kinds of keys. An assignment to a secret name
// (PGPASSWORD=…) is no kind of key and is not in it. Needles are shared by all
// callers and are only for reading.
func Kinds() []Kind { return slices.Clone(compiledKinds()) }

// compiledKinds is apart from the mask, which starts without these patterns.
var compiledKinds = sync.OnceValue(func() []Kind {
	kinds := make([]Kind, len(kindRows))
	for i, row := range kindRows {
		var needles, exact, loose []string
		for _, form := range row.forms {
			needles = append(needles, form.needles...)
			exact = append(exact, form.pattern(form.exact))
			loose = append(loose, form.pattern(cmp.Or(form.loose, form.exact)))
		}
		kinds[i] = Kind{
			Name:    row.name,
			Needles: needles,
			Exact:   regexp.MustCompile(strings.Join(exact, "|")),
			Loose:   regexp.MustCompile(strings.Join(loose, "|")),
		}
	}
	return kinds
})

// keyForm is one way a key is written. The exact patterns and the mask both take
// the prefixes from here.
type keyForm struct {
	needles []string // the prefixes; for a key without one, a text it always has
	exact   string   // the pattern of Kind.Exact, %s standing for the needles
	loose   string   // the same for Kind.Loose, when it differs

	// What the mask takes for a token after a prefix. Zero maskBody: the mask does
	// not know the form.
	maskClass bodyClass
	maskBody  int // the least length of the body
}

func (f keyForm) pattern(format string) string {
	return fmt.Sprintf(format, "(?:"+strings.Join(f.needles, "|")+")")
}

// maskVariants are the tokens the mask looks for in the forms.
func maskVariants(forms ...keyForm) []tokenVariant {
	var variants []tokenVariant
	for _, form := range forms {
		for _, prefix := range form.needles {
			variants = append(variants, tokenVariant{prefix, form.maskClass, len(prefix) + form.maskBody})
		}
	}
	return variants
}

// A Slack token starts its body with digits and ends in a random part; names and
// build numbers after the same prefixes have no such part.
const slackExact = `\b%s[0-9]+-(?:[A-Za-z0-9]+-)*[A-Za-z0-9]{20,}`

var (
	privateKey = keyForm{
		needles: []string{"-----BEGIN "},
		exact:   `%s(?:RSA |EC |DSA |OPENSSH )?PRIVATE KEY-----`,
	}
	awsKeyID = keyForm{
		needles: []string{"AKIA"},
		exact:   `%s[0-9A-Z]{16}`,
	}
	stripeKey = keyForm{
		needles:   []string{"sk_live_", "sk_test_", "rk_live_", "rk_test_"},
		exact:     `['"]%s[A-Za-z0-9]{20,}['"]`,
		loose:     `\b%s[A-Za-z0-9]{20,}\b`,
		maskClass: alphaNum, maskBody: 16,
	}
	// A publishable key is made to be public: only the mask takes it for a secret.
	stripePublishableKey = keyForm{
		needles:   []string{"pk_live_", "pk_test_"},
		maskClass: alphaNum, maskBody: 16,
	}
	githubToken = keyForm{
		needles:   []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"},
		exact:     `\b%s[A-Za-z0-9]{36,}\b`,
		maskClass: alphaNum, maskBody: 30,
	}
	githubFineGrainedToken = keyForm{
		needles:   []string{"github_pat_"},
		exact:     `\b%s[A-Za-z0-9_]{60,}`,
		maskClass: alphaUnderscore, maskBody: 30,
	}
	anthropicKey = keyForm{
		needles:   []string{"sk-ant-"},
		exact:     `\b%s[A-Za-z0-9_-]{40,}`,
		maskClass: tokenChars, maskBody: 20,
	}
	openAIKey = keyForm{
		needles:   []string{"sk-proj-"},
		exact:     `\b%s[A-Za-z0-9_-]{40,}`,
		maskClass: tokenChars, maskBody: 20,
	}
	slackToken = keyForm{
		needles:   []string{"xoxa-", "xoxb-", "xoxe-", "xoxo-", "xoxp-", "xoxr-", "xoxs-"},
		exact:     slackExact,
		maskClass: alphaDash, maskBody: 10,
	}
	slackUnmaskedToken = keyForm{
		needles: []string{"xoxc-", "xoxd-", "xapp-", "xwfp-"},
		exact:   slackExact,
	}
	// The id of the bot, a colon and exactly 35 characters: no hash has that
	// length. A URL of the API has bot right before the id.
	telegramToken = keyForm{
		needles: []string{":"},
		exact:   `(?:^|[^A-Za-z0-9]|\bbot)[0-9]{8,10}%s[A-Za-z0-9_-]{35}(?:$|[^A-Za-z0-9_-])`,
	}
	// Exactly 35 characters too; \b would let go a key ending in a hyphen.
	googleKey = keyForm{
		needles:   []string{"AIza"},
		exact:     `\b%s[A-Za-z0-9_-]{35}(?:$|[^A-Za-z0-9_-])`,
		maskClass: tokenChars, maskBody: 30,
	}
	googleOAuthSecret = keyForm{
		needles: []string{"GOCSPX-"},
		exact:   `['"]%s[A-Za-z0-9_-]{20,}['"]`,
		loose:   `\b%s[A-Za-z0-9_-]{20,}\b`,
	}
	resendKey = keyForm{
		needles: []string{"re_"},
		exact:   `['"]%s[A-Za-z0-9_-]{20,}['"]`,
		loose:   `\b%s[A-Za-z0-9_-]{20,}\b`,
	}
	gitlabToken = keyForm{
		needles:   []string{"glpat-"},
		exact:     `\b%s[A-Za-z0-9_-]{20,}`,
		maskClass: tokenChars, maskBody: 16,
	}
	// The header and the claims are JSON objects: eyJ is {" in base64, and the claims may have white space after the
	// brace, eyA, ewo, ew0 or ewk.
	jwt = keyForm{
		needles: []string{"eyJ"},
		exact:   `['"]%s[A-Za-z0-9_-]{20,}\.e(?:y[JA]|w[o0k])[A-Za-z0-9_-]{17,}\.[A-Za-z0-9_-]{20,}['"]`,
		loose:   `%s[A-Za-z0-9_-]*\.e(?:y[JA]|w[o0k])[A-Za-z0-9_-]*\.[A-Za-z0-9_-]*`,
	}
)

// kindRows is the table behind Kinds.
var kindRows = [...]struct {
	name  string
	forms []keyForm
}{
	{"private-key", []keyForm{privateKey}},
	{"aws", []keyForm{awsKeyID}},
	{"stripe", []keyForm{stripeKey}},
	{"github", []keyForm{githubToken, githubFineGrainedToken}},
	{"anthropic", []keyForm{anthropicKey}},
	{"openai", []keyForm{openAIKey}},
	{"slack", []keyForm{slackToken, slackUnmaskedToken}},
	{"telegram", []keyForm{telegramToken}},
	{"google", []keyForm{googleKey}},
	{"google-oauth", []keyForm{googleOAuthSecret}},
	{"resend", []keyForm{resendKey}},
	{"jwt", []keyForm{jwt}},
	{"gitlab", []keyForm{gitlabToken}},
}
