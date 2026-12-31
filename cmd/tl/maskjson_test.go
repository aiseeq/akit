package main

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/secretmask"
)

// The short ways of a JSON string give what encoding/json does: decodeJSONString its content, canonicalJSON whether
// Marshal writes it so, the parser its end.
func TestJSONStringShortWays(t *testing.T) {
	t.Parallel()
	pieces := []string{"a", "word ", "я", "\U0001f600", "<", ">", "&", "/", `\/`, `\\`, `\"`, `\n`, `\t`, `\r`, `\b`, `\f`,
		`\u0041`, `\u001b`, `\u001B`, `\u003c`, `\u2028`, `\u00e9`, `\ud83d\ude00`, `\uD83D\uDE00`, `\ud83d`, `\\ud83d`, "\u2028", "\u20ac", "\xff", "\xe2", "\x7f", "\ufffd"}
	r := rand.New(rand.NewPCG(5, 6))
	canonical := 0
	for range 50_000 {
		var b strings.Builder
		for range r.IntN(6) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		content := b.String()
		token := `"` + content + `"`
		var want string
		if err := json.Unmarshal([]byte(token), &want); err != nil {
			t.Fatal(err)
		}
		if got, err := decodeJSONString(token); err != nil || got != want {
			t.Fatalf("decodeJSONString(%q) = %q, %v, want %q", token, got, err, want)
		}
		if canonicalJSON(token) {
			canonical++
			if encoded, _ := json.Marshal(want); string(encoded) != token {
				t.Fatalf("canonicalJSON(%q) holds, Marshal writes %q", token, encoded)
			}
		}
		if start, end, err := (&jsonScalarParser{s: token + `:"x"`}).stringToken(); err != nil || start != 0 || end != len(token) {
			t.Fatalf("stringToken(%q) = %d, %d, %v", token, start, end, err)
		}
	}
	if canonical < 10_000 {
		t.Errorf("only %d canonical strings", canonical)
	}
}

// A pair read as it stands in the line hides what the pair encoded anew does.
func TestMaskJSONPairInPlace(t *testing.T) {
	plainMask(t)
	key := "sk" + "-proj-" + strings.Repeat("x9Y8", 7)
	for _, value := range []string{"plain", "Zq7xW9vK2mPq", key, "a\n" + key, "a<" + key, "tab\token=Zq7xW9vK2mPq", "say \"" + key + "\"", "\u2028", ""} {
		for _, name := range []string{"text", "password", "api_key", "a<b", "name"} {
			compact, err := json.Marshal(map[string]string{name: value})
			if err != nil {
				t.Fatal(err)
			}
			got, err := maskJSONLine(string(compact))
			if err != nil {
				t.Fatal(err)
			}
			// A space after the colon takes the way that encodes the pair.
			i := len(name) + len(`{"":`) + strings.Count(string(compact[:12]), `\u003c`)*5
			spaced, err := maskJSONLine(string(compact[:i]) + " " + string(compact[i:]))
			if err != nil {
				t.Fatal(err)
			}
			if spaced != got[:i]+" "+got[i:] {
				t.Errorf("%s: %q in place, %q encoded", name, got, spaced)
			}
			if strings.Contains(got, key) || name == "password" && strings.Contains(got, "Zq7xW9vK2mPq") {
				t.Errorf("%s: a secret is shown: %q", name, got)
			}
		}
	}
	if masked, _ := secretmask.Mask(key); masked == key {
		t.Fatal("the made up key is no secret")
	}
}
