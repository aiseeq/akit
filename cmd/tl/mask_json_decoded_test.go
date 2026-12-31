package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func unicodeJSON(s string, all bool) string {
	var b strings.Builder
	for i, r := range s {
		if all || i == 0 {
			fmt.Fprintf(&b, `\u%04x`, r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func TestMaskJSONDecodedSecrets(t *testing.T) {
	plainMask(t)
	secrets := map[string]string{
		"private-key": "-----BEGIN RSA " + "PRIVATE KEY-----\n" + strings.Repeat("Ab1", 20) + "\n-----END RSA " + "PRIVATE KEY-----",
		"sk_live":     "sk" + "_live_" + strings.Repeat("a1B2", 5),
		"sk":          "sk" + "-proj-" + strings.Repeat("x9Y8", 6),
		"github":      "github" + "_pat_" + strings.Repeat("A1b", 7) + "A_" + strings.Repeat("C2d", 19) + "C2",
		"slack":       "xo" + "xb-123456789-987654321-" + strings.Repeat("A1b", 8),
		"aws":         "AK" + "IA" + strings.Repeat("Z9", 8),
		"google":      "AI" + "za" + strings.Repeat("A1b", 11) + "A1",
	}
	for name, secret := range secrets {
		for mode := range 3 {
			t.Run(fmt.Sprintf("%s/%d", name, mode), func(t *testing.T) {
				encoded, _ := json.Marshal(secret)
				content := string(encoded[1 : len(encoded)-1])
				if mode > 0 {
					content = unicodeJSON(secret, mode == 2)
					if mode == 1 {
						content = unicodeJSON(secret[:1], true) + string(encoded[2:len(encoded)-1])
					}
				}
				line := `{"text":"before ` + content + ` after"}`
				got, err := maskJSONLine(line)
				var result map[string]string
				if err != nil || json.Unmarshal([]byte(got), &result) != nil || strings.Contains(result["text"], secret) || !strings.Contains(result["text"], "before ") || !strings.Contains(result["text"], " after") {
					t.Fatalf("mask failed: %q, %v", got, err)
				}
			})
		}
	}
	for _, name := range []string{"password", "token", "api_key", "authorization"} {
		for mode := range 3 {
			t.Run(fmt.Sprintf("field/%s/%d", name, mode), func(t *testing.T) {
				key := name
				if mode > 0 {
					key = unicodeJSON(name, mode == 2)
				}
				secret := "Zq7xW9vK2mPq8Rt"
				line := `{"` + key + `":"` + unicodeJSON(secret, mode == 2) + `"}`
				got, err := maskJSONLine(line)
				var result map[string]string
				if err != nil || json.Unmarshal([]byte(got), &result) != nil || strings.Contains(result[name], secret) {
					t.Fatalf("field mask failed: %q, %v", got, err)
				}
			})
		}
	}
}

func TestMaskJSONDecodedPreservesSafeText(t *testing.T) {
	plainMask(t)
	line := `{"text":"SAFELEFT password=\"hunter2pass\" SAFERIGHT"}`
	got, err := maskJSONLine(line)
	var result map[string]string
	if err != nil || json.Unmarshal([]byte(got), &result) != nil || strings.Contains(result["text"], "hunter2pass") || !strings.Contains(result["text"], "SAFELEFT") || !strings.Contains(result["text"], "SAFERIGHT") {
		t.Fatalf("safe text lost: %q, %v", got, err)
	}
	unchanged := `{"note":"\u0061","number":123456789123456789123456789}`
	got, err = maskJSONLine(unchanged)
	if err != nil || got != unchanged {
		t.Fatalf("changed unmasked line: %q, %v", got, err)
	}
}

func TestMaskJSONDecodedMultiValueContext(t *testing.T) {
	plainMask(t)
	for _, line := range []string{
		`{"pass\u0077ord":["Vvalue123"]}`,
		`{"name":"pass\u0077ord","value":"Vvalue123"}`,
		`{"pass\u0077ord":{"value":"Vvalue123"}}`,
		`{"pass\u0077ord":123456789123456789}`,
	} {
		got, err := maskJSONLine(line)
		if err != nil || !json.Valid([]byte(got)) || strings.Contains(got, "Vvalue123") || strings.Contains(got, "123456789123456789") {
			t.Fatalf("context leaked: %q, %v", got, err)
		}
	}
}

func TestMaskJSONPreservesStructureAndUnchangedTokens(t *testing.T) {
	plainMask(t)
	secret := "sk" + "-proj-" + strings.Repeat("x9Y8", 6)
	line := ` { "z" : [true, null, 123456789123456789, {"safe":"\u0061"}], "text":"left ` + secret + ` right", "password":123456789, "end":false } `
	got, err := maskJSONLine(line)
	if err != nil || !json.Valid([]byte(got)) {
		t.Fatalf("invalid: %q %v", got, err)
	}
	want := ` { "z" : [true, null, 123456789123456789, {"safe":"\u0061"}], "text":"left [скрыто:sk] right", "password":"[скрыто:password]", "end":false } `
	if got != want {
		t.Fatalf("structure or unchanged bytes changed: %q", got)
	}
}

func TestMaskJSONDoesNotTreatNestedNameAsFieldContext(t *testing.T) {
	plainMask(t)
	for _, line := range []string{
		`{"name":{"note":"password"},"value":"ordinary"}`,
		`{"name":["password"],"value":"ordinary"}`,
	} {
		got, err := maskJSONLine(line)
		if err != nil || got != line {
			t.Fatalf("changed ordinary JSON: %q, %v", got, err)
		}
	}
}

// A quote inside a value under a secret key must not end the masked span early.
func TestMaskJSONQuoteInsideKeyedSecret(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`{"type":"attachment","password":"prefix\u0022hunter2pass"}`,
		`{"type":"attachment","password":"prefix\"hunter2pass"}`,
		`{"type":"attachment","password":"prefix\\hunter2pass"}`,
		`{"type":"attachment","pass\u0077ord":"a\"b\"hunter2pass"}`,
	} {
		got, err := maskJSONLine(line)
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(got), &result); err != nil {
			t.Fatalf("%s: невалидный JSON %q: %v", line, got, err)
		}
		if strings.Contains(fmt.Sprint(result), "hunter2pass") {
			t.Fatalf("%s: секрет в выводе: %s", line, got)
		}
	}
}
