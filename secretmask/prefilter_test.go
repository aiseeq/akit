package secretmask

import (
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// madeText joins pieces at random: secrets of every token kind next to each other and to what surrounds them.
func madeText(r *rand.Rand) string {
	body := func(n int) string {
		const set = "abcxyzABCXYZ0123456789"
		var b strings.Builder
		for range n {
			b.WriteByte(set[r.IntN(len(set))])
		}
		return b.String()
	}
	pieces := []func() string{
		func() string {
			variants := patterns()[r.IntN(len(patterns()))].variants
			if len(variants) == 0 {
				return "AK" + "IA" + strings.ToUpper(body(16))
			}
			v := variants[r.IntN(len(variants))]
			return v.prefix + body(v.minLength-len(v.prefix)-1+r.IntN(4))
		},
		func() string { return "-----BEGIN RSA PRIVATE " + "KEY-----\n" + body(40) },
		func() string {
			names := []string{"password", "TOKEN", "api_key", "pa\u017f\u017fword", "to\u212aen", "passphrase", "пароль"}
			ends := []string{"=", ": ", " ", "\": \"", ":="}
			return names[r.IntN(len(names))] + ends[r.IntN(len(ends))] + body(12)
		},
		func() string {
			tools := []string{"sshpass -p ", "mysql -p", "mariadb -p", "redis-cli -a ", "mongo -p ", "docker login -p ", "htpasswd -b f u ", "gh --with-token <<< ", "curl -u a:"}
			return tools[r.IntN(len(tools))] + body(9)
		},
		func() string { return "echo " + body(9) + " | sudo -S ls" },
		func() string {
			other := []string{" ", " ", "\n", "-", "--", "'", "\"", "\\n", "_", ";", "[скрыто:sk len=23 #ab12cd]", "[скрыто:sk]", "\ue000", "\xee", "text", "https://u:"}
			return other[r.IntN(len(other))]
		},
	}
	var b strings.Builder
	for range 1 + r.IntN(8) {
		b.WriteString(pieces[r.IntN(len(pieces))]())
	}
	return b.String()
}

// The needles only save work: the kinds of tokens the scan rules out have no match.
func TestScanRulesOutOnlyAbsentTokens(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	found := make([]int, len(patterns()))
	for range 20_000 {
		text := madeText(r)
		seen := scanText(text)
		for i, p := range patterns() {
			var matches [][]int
			if p.re != nil {
				matches = p.re.FindAllStringIndex(text, -1)
			} else {
				matches, _ = findTokenMatches(text, p, nil)
			}
			if len(matches) != 0 {
				found[i]++
				if seen.tokens&(1<<i) == 0 {
					t.Fatalf("%s is in %q, the scan rules it out", p.kind, text)
				}
			}
		}
		segments := commandSegments(text)
		if got, want := toolPasswordMatches(text, segments, seen.groups), toolPasswordMatches(text, segments, anchorTool); !slices.Equal(got, want) {
			t.Fatalf("tools of %q: %v, without the scan %v", text, got, want)
		}
	}
	for i, n := range found {
		if n < 100 {
			t.Errorf("only %d texts have a token of pattern %d", n, i)
		}
	}
}

// nextFlag finds what the expression it stands for does.
func TestNextFlag(t *testing.T) {
	flagRE := regexp.MustCompile("(?i)(?:^|[ \\t\\r\\n'\"`])--?([a-z0-9_.-]+)")
	r := rand.New(rand.NewPCG(3, 4))
	pieces := []string{"-", "-", "-", "--", " ", "\t", "\n", "\r", "'", "\"", "`", "a", "Z9", "_", ".", "=", "\u017f", "\u212a", "я", "\xc5", "\xe2\x84"}
	for range 100_000 {
		var b strings.Builder
		for range r.IntN(9) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		text := b.String()
		var got, want [][3]int // the space before, the name, the end
		for next := 0; ; {
			start, end, ok := nextFlag(text, next)
			if !ok {
				break
			}
			name := start + 1
			if end > name+1 && text[name] == '-' {
				name++
			}
			got = append(got, [3]int{max(start-1, 0), name, end})
			next = end
		}
		for _, ix := range flagRE.FindAllStringSubmatchIndex(text, -1) {
			want = append(want, [3]int{ix[0], ix[2], ix[3]})
		}
		if !slices.Equal(got, want) {
			t.Fatalf("options of %q: %v, want %v", text, got, want)
		}
	}
}

// A marker drawn before stays whole in a text with nothing else to hide.
func TestTaggerKeepsDrawnMarkerAlone(t *testing.T) {
	tagger, err := NewTagger([]byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	const text = "_[скрыто:sk len=23 #ab12cd]"
	if got, _ := tagger.Mask(text); got != text {
		t.Errorf("Mask(%q) = %q", text, got)
	}
}
