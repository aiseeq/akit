package secretmask

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// kindCase holds invented keys of a kind, built from parts so that the source
// has nothing that looks like a key, and ordinary texts that start like one.
type kindCase struct {
	keys     []string
	ordinary []string
	quoted   bool // Exact wants quotes round the key
}

func kindCases() map[string]kindCase {
	r := strings.Repeat
	each := func(body string, prefixes ...string) []string {
		var keys []string
		for _, prefix := range prefixes {
			keys = append(keys, prefix+body)
		}
		return keys
	}
	return map[string]kindCase{
		"private-key": {
			keys: []string{
				"-----BEGIN " + "PRIVATE KEY-----", "-----BEGIN " + "RSA PRIVATE KEY-----", "-----BEGIN " + "EC PRIVATE KEY-----",
				"-----BEGIN " + "DSA PRIVATE KEY-----", "-----BEGIN " + "OPENSSH PRIVATE KEY-----",
			},
			ordinary: []string{"-----BEGIN PUBLIC KEY-----", "-----BEGIN CERTIFICATE-----", "-----BEGIN the PRIVATE KEY part-----"},
		},
		"aws": {
			keys:     each(r("Z9", 8), "AK"+"IA"),
			ordinary: []string{"AKIA", "AKIA_ACCESS_KEY_ID_OF_THE_BUCKET", "AKIAccessKeyIdOfTheBucket"},
		},
		"stripe": {
			keys:     each(r("a1B2", 6), "sk"+"_live_", "sk"+"_test_", "rk"+"_live_", "rk"+"_test_"),
			ordinary: []string{`"sk_live_short"`, `"sk_test_the_key_of_the_test_shop"`, "sk" + "_live_KeyOfTheShopInTheSettings"},
			quoted:   true,
		},
		"github": {
			keys:     append(each(r("aB3", 12), "gh"+"p_", "gh"+"o_", "gh"+"u_", "gh"+"s_", "gh"+"r_"), "github"+"_pat_11"+r("Ab3", 20)),
			ordinary: []string{"ghp_short", "ghs_the_token_of_the_server_for_the_nightly_build", "github_pat_", "github_pat_of_the_user"},
		},
		"anthropic": {
			keys:     each("api03-"+r("xY7_", 10), "sk"+"-ant-"),
			ordinary: []string{"sk-ant-api03", "sk-ant-the-key-of-your-account"},
		},
		"openai": {
			keys:     each(r("Qw9-", 10), "sk"+"-proj-"),
			ordinary: []string{"sk-proj-name", "sk-proj-the-key-of-your-project"},
		},
		"slack": {
			keys: append(
				each("1234567890-1234567890-"+r("zZ1", 8), "xo"+"xa-", "xo"+"xb-", "xo"+"xc-", "xo"+"xd-", "xo"+"xe-", "xo"+"xo-", "xo"+"xp-", "xo"+"xr-", "xo"+"xs-"),
				"xa"+"pp-1-A12345678-1234567890-"+r("a1", 32), "xw"+"fp-1234567890-"+r("b2", 20), "xo"+"xe.xa"+"pp-1-A12345678-1234567890-"+r("a1", 32)),
			ordinary: []string{
				"xoxo-hugs-and-kisses-2026", "xoxo-2026-hugs-and-kisses", "xoxb-your-token-of-the-bot", "xapp-config", "xapp-1-build-2026",
				"xwfp-1-2026-11-14", "xoxp-1234567890-nightly-build",
			},
		},
		"telegram": {
			keys: []string{"1234567890" + ":" + r("Aa-_3", 7), "https://api.example.com/bot" + "12345678" + ":" + r("Zz9", 11) + "_x/getMe"},
			ordinary: []string{
				"2026-11-14 10:20:30 host:5432 12345678:80",
				"1234567890:" + r("a", 34), "1234567890:" + r("a1", 20), "x1234567890:" + r("a", 35), "12345678901:" + r("a", 35),
			},
		},
		"google": {
			keys:     []string{"AI" + "za" + r("A1b", 11) + "A1", "AI" + "za" + r("A1b", 11) + "A-"},
			ordinary: []string{"AIza", "AIzaKeyOfTheMapsPage", "AIza-" + r("word-", 12), "AIza" + r("a", 34), "AIza" + r("a", 36)},
		},
		"google-oauth": {
			keys:     each(r("Bc4_", 7), "GOC"+"SPX-"),
			ordinary: []string{`"GOCSPX-secret"`, "GOC" + "SPX-the-secret-of-your-client", `"GOCSPX- is the prefix of a client secret"`},
			quoted:   true,
		},
		"resend": {
			keys:     each(r("d5Ef", 2)+"_"+r("g6Hi", 6), "re"+"_"),
			ordinary: []string{"re_used := compute()", `"re_used"`, "re" + "_render_the_whole_page_again(x)", `"re_send the letter to all the people"`},
			quoted:   true,
		},
		"gitlab": {
			keys:     []string{"glpat-" + r("aB_3-", 4)},
			ordinary: []string{"glpat-short", "glpat-<token of the project>", "the glpat- prefix"},
		},
		"jwt": {
			// the claims after the brace: a quote, a space, a line break, CRLF, a tab
			keys: each(r("g8", 12)+"."+r("h_9", 14), "ey"+"J"+r("f7", 12)+".ey"+"J", "ey"+"J"+r("f7", 12)+".ey"+"A", "ey"+"J"+r("f7", 12)+".ew"+"o",
				"ey"+"J"+r("f7", 12)+".ew"+"0", "ey"+"J"+r("f7", 12)+".ew"+"k"),
			ordinary: []string{
				`"eyJ"`, `"eyJ.eyJ."`, `"eyJ` + r("f7", 20) + `"`, `"eyJ` + r("f7", 12) + "." + r("g8", 12) + "." + r("h9", 12) + `"`,
				"eyJ" + r("f7", 12) + ".eyJ" + r("g8", 12) + ".sig",
			},
			quoted: true,
		},
	}
}

// The names are stored by callers: a new kind is added here, a name never changes.
func TestKindNamesAreStable(t *testing.T) {
	want := []string{"private-key", "aws", "stripe", "github", "anthropic", "openai", "slack", "telegram", "google", "google-oauth", "resend", "jwt", "gitlab"}
	var got []string
	for _, kind := range Kinds() {
		got = append(got, kind.Name)
	}
	if !slices.Equal(got, want) {
		t.Errorf("kinds %q, want %q", got, want)
	}
	if cases := slices.Sorted(maps.Keys(kindCases())); !slices.Equal(cases, slices.Sorted(slices.Values(want))) {
		t.Errorf("cases are for %q, want one for every kind", cases)
	}
}

func TestKindsRecognizeKeys(t *testing.T) {
	cases := kindCases()
	for _, kind := range Kinds() {
		c := cases[kind.Name]
		unseen := slices.Clone(kind.Needles)
		for i, key := range c.keys {
			for _, quote := range []string{`"`, "'"} {
				text := "key: " + quote + key + quote + ", next"
				for _, other := range Kinds() {
					if got, want := other.Exact.MatchString(text), other.Name == kind.Name; got != want {
						t.Errorf("%s key %d in quotes: Exact of %s matches: %v", kind.Name, i, other.Name, got)
					}
				}
				if !kind.Loose.MatchString(text) {
					t.Errorf("%s key %d in quotes: Loose does not match", kind.Name, i)
				}
			}
			for _, text := range []string{key, "NAME=" + key + "\n"} {
				if got := kind.Exact.MatchString(text); got == c.quoted {
					t.Errorf("%s key %d without quotes: Exact matches: %v", kind.Name, i, got)
				}
				match := kind.Loose.FindString(text)
				if match == "" {
					t.Errorf("%s key %d without quotes: Loose does not match", kind.Name, i)
				}
				if !slices.ContainsFunc(kind.Needles, func(needle string) bool { return strings.Contains(match, needle) }) {
					t.Errorf("%s key %d: no needle stands in the match", kind.Name, i)
				}
			}
			unseen = slices.DeleteFunc(unseen, func(needle string) bool { return strings.Contains(key, needle) })
		}
		if len(unseen) != 0 {
			t.Errorf("%s: no key for the needles %q", kind.Name, unseen)
		}
	}
}

func TestExactLeavesOrdinaryText(t *testing.T) {
	cases := kindCases()
	for _, kind := range Kinds() {
		c := cases[kind.Name]
		if len(c.ordinary) == 0 {
			t.Errorf("%s: no ordinary text", kind.Name)
		}
		for _, text := range c.ordinary {
			if !slices.ContainsFunc(kind.Needles, func(needle string) bool { return strings.Contains(text, needle) }) {
				t.Errorf("%s: %q has no needle of the kind and proves nothing", kind.Name, text)
			}
			if kind.Exact.MatchString(text) {
				t.Errorf("%s: Exact takes %q for a key", kind.Name, text)
			}
		}
	}
}

// A form that the mask starts or stops to hide changes the output of every
// caller: the list below has to change with it.
func TestMaskHidesKindsOfTheTable(t *testing.T) {
	visible := map[string][]string{
		"slack":        {"xoxc-", "xoxd-", "xapp-", "xwfp-"},
		"telegram":     {":"},
		"google-oauth": {"GOCSPX-"},
		"resend":       {"re_"},
		"jwt":          {"eyJ"},
	}
	cases := kindCases()
	for _, kind := range Kinds() {
		for i, key := range cases[kind.Name].keys {
			needle := kind.Needles[slices.IndexFunc(kind.Needles, func(needle string) bool { return strings.Contains(key, needle) })]
			got, _ := Mask("before '" + key + "' after")
			if hidden, want := !strings.Contains(got, key), !slices.Contains(visible[kind.Name], needle); hidden != want {
				t.Errorf("%s key %d (%s): hidden: %v, want %v", kind.Name, i, needle, hidden, want)
			}
		}
	}
}

// A publishable key stands in the page of a shop for all to read: no reason to
// refuse a commit, while the mask goes on hiding it.
func TestPublishableStripeKeyIsNoReasonToRefuse(t *testing.T) {
	for _, prefix := range []string{"pk" + "_live_", "pk" + "_test_"} {
		text := `"` + prefix + strings.Repeat("a1B2", 6) + `"`
		for _, kind := range Kinds() {
			if kind.Exact.MatchString(text) || kind.Loose.MatchString(text) {
				t.Errorf("%s takes a %s key for its own", kind.Name, prefix)
			}
		}
		if got, _ := Mask(text); got != `"[скрыто:sk_live]"` {
			t.Errorf("the mask leaves a %s key", prefix)
		}
	}
}
