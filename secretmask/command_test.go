package secretmask

import (
	"fmt"
	"strings"
	"testing"
)

func TestMaskCommandHidesTicketForms(t *testing.T) {
	r := strings.Repeat
	glpat := "glpat-" + r("aB_3-", 4)

	tests := []struct {
		in, kind string
	}{
		{"tool bearer " + "secretvalue" + " x", "token"},
		{"x password " + "hunter2" + " y", "password"},
		{"app passwd " + "qwe", "password"},
		{"app token " + "qwe" + " rest", "token"},
		{"app secret " + "qwe", "token"},
		{"app auth " + "qwe" + " rest", "token"},
		{"app api-key " + "qwe" + " rest", "token"},
		{"app apikey " + "qwe" + " rest", "token"},
		{"app API_KEY: " + "qwe" + " rest", "token"},
		{"app auth_token: " + "qwe", "token"},
		{"app AUTH=" + "qwe" + " rest", "token"},
		{"run sk-" + "abcdefghijklmnopqrstuv", "sk"},
		{"run sk_" + "abcdefghijklmnopqrstuv", "sk"},
		{"run ghp_" + strings.Repeat("a", 16), "github"},
		{"run gho_" + strings.Repeat("b", 16), "github"},
		{"run xoxb-" + strings.Repeat("c", 16), "slack"},
		{"run xoxp-" + strings.Repeat("d", 16), "slack"},
		{"run " + glpat, "gitlab"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got := MaskCommand(tt.in)
			fields := strings.Fields(tt.in)
			valueAt := 2
			if strings.HasPrefix(tt.in, "run ") {
				valueAt = 1
			}
			value := fields[valueAt]
			if strings.Contains(tt.in, "AUTH=") {
				value = "qwe"
			}
			if strings.Contains(got, value) || !strings.Contains(got, "[скрыто:"+tt.kind+"]") {
				t.Errorf("got %q, want hidden %s value", got, tt.kind)
			}
		})
	}
}

// TestMaskCommandHidesTheWholeValue takes the names in a row, the quotes and the long names that a first word after the
// name would miss.
func TestMaskCommandHidesTheWholeValue(t *testing.T) {
	for in, want := range map[string]string{
		"app auth bearer s3cr3tval x":                 "app auth bearer [скрыто:token] x",
		"app token: bearer qwe":                       "app token: bearer [скрыто:token]",
		"app AUTH=bearer qwe":                         "app AUTH=bearer [скрыто:token]",
		"app password password hunter2":               "app password password [скрыто:password]",
		"app auth: basic dXNlcjpw":                    "app auth: basic [скрыто:token]",
		"app auth basic dXNlcjpw":                     "app auth basic [скрыто:token]",
		"app auth client_secret qwe":                  "app auth [скрыто:token] [скрыто:token]",
		`app password "hunter2"`:                      `app password "[скрыто:password]"`,
		"app bearer 'secretvalue'":                    "app bearer '[скрыто:token]'",
		`bash -c 'app password "hunter2 x"'`:          `bash -c 'app password "[скрыто:password]"'`,
		`sh -c "app password \"hunter2 x\" y"`:        `sh -c "app password \"[скрыто:password]\" y"`,
		`sh -c 'app password hunter2'`:                `sh -c 'app password [скрыто:password]'`,
		"app password hunter;2&3|4 x":                 "app password [скрыто:password] x",
		"app password=p|qz9 x":                        "app password=[скрыто:password] x",
		"app password=p;qz9 x":                        "app password=[скрыто:password] x",
		"app --token  Zuw|Zp x":                       "app --token  [скрыто:token] x",
		`app '{"password":"hunter2"}' x`:              `app '{"password":"[скрыто:password]"}' x`,
		"app access_token qwe":                        "app access_token [скрыто:token]",
		"DB_PASSWORD hunter2":                         "DB_PASSWORD [скрыто:password]",
		"app private_token qwe":                       "app private_token [скрыто:token]",
		"app secret_key qwe":                          "app secret_key [скрыто:token]",
		"app token qwe secret zzz":                    "app token [скрыто:token] secret [скрыто:token]",
		"app password [скрыто:password],my_token=qwe": "app password [скрыто:password],my_token=[скрыто:token]",
	} {
		if got := MaskCommand(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
		if again := MaskCommand(want); again != want {
			t.Errorf("second masking changed %q to %q", want, again)
		}
	}
}

func TestMaskCommandLeavesOrdinaryCommandsAndIsIdempotent(t *testing.T) {
	for _, in := range []string{
		"bash -c 'while :; do :; done'",
		"tar -cf a.tar dir",
		"until grep -q DONE out.txt; do sleep 60; done",
		"token --help",
		"app auth --verbose run",
		`app password ""`,
		"app password [скрыто:password] x",
		"password",
	} {
		if got := MaskCommand(in); got != in {
			t.Errorf("%q changed to %q", in, got)
		}
	}
	for _, in := range []string{"password hunter2", "tool bearer secretvalue x", "run sk-abcdefghijklmnopqrstuv"} {
		once := MaskCommand(in)
		if twice := MaskCommand(once); twice != once {
			t.Errorf("second masking changed %q to %q", once, twice)
		}
	}
}

func TestGitlabTokenInText(t *testing.T) {
	value := "glpat-" + strings.Repeat("a3_-", 4)
	if got, found := Mask("take " + value + " for it"); got != "take [скрыто:gitlab] for it" || found["gitlab"] != 1 {
		t.Errorf("got %q, counts %v", got, found)
	}
	bare := "glpat-" + strings.Repeat("aB_-", 4)
	if got, _ := Mask(bare); got != bare {
		t.Errorf("without a digit: %q became %q", bare, got)
	}
	if got := MaskCommand(bare); got != "[скрыто:gitlab]" {
		t.Errorf("in a command line: %q became %q", bare, got)
	}
}

func TestMaskPlainTextNamesStillUnchanged(t *testing.T) {
	for _, in := range []string{"пароль от почты", "token bucket", "secret of success"} {
		got, found := Mask(in)
		if got != in || len(found) != 0 {
			t.Errorf("%q changed to %q (%v)", in, got, found)
		}
	}
}

func BenchmarkMaskCommandLongPlainLine(b *testing.B) {
	for _, kib := range []int{50, 100} {
		b.Run(fmt.Sprintf("%dKB", kib), func(b *testing.B) {
			line := strings.Repeat("ordinary command argument ", kib*1024/26)
			b.SetBytes(int64(len(line)))
			b.ResetTimer()
			for range b.N {
				MaskCommand(line)
			}
		})
	}
}

func BenchmarkMaskCommandPasswordRepeat(b *testing.B) {
	for _, kib := range []int{50, 100} {
		b.Run(fmt.Sprintf("%dKB", kib), func(b *testing.B) {
			line := strings.Repeat("password ", kib*1024/9)
			b.SetBytes(int64(len(line)))
			b.ResetTimer()
			for range b.N {
				MaskCommand(line)
			}
		})
	}
}

// TestMaskCommandAuthorIsNoName: author has auth in it and names no secret, authorization and a longer name do.
func TestMaskCommandAuthorIsNoName(t *testing.T) {
	for in, want := range map[string]string{
		`git commit -m "x Co-Authored-By: Claude Opus"`: `git commit -m "x Co-Authored-By: Claude Opus"`,
		"git log --author=Name -3":                      "git log --author=Name -3",
		"tool authors list":                             "tool authors list",
		"tool --author auth_token=qwe":                  "tool --author auth_token=[скрыто:token]",
		"tool --author token qwe":                       "tool --author token [скрыто:token]",
		"tool author: bearer qwe":                       "tool author: bearer [скрыто:token]",
		"tool AUTHOR_KEY=qwe":                           "tool AUTHOR_KEY=[скрыто:token]",
		"tool --authority-key qwe":                      "tool --authority-key [скрыто:token]",
		"tool authOrgKey=qwe":                           "tool authOrgKey=[скрыто:token]",
		"tool author_token=qwe":                         "tool author_token=[скрыто:token]",
		"tool author-password qwe":                      "tool author-password [скрыто:password]",
		"tool authorization qwe":                        "tool authorization [скрыто:token]",
		"curl -H 'X-Auth-Key: qwe'":                     "curl -H 'X-Auth-Key: [скрыто:token]'",
	} {
		if got := MaskCommand(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// TestMaskCommandValueWithNamesInQuotes: a value that ends in a name was read again from its beginning, and the two
// readings of it overlapped.
func TestMaskCommandValueWithNamesInQuotes(t *testing.T) {
	for in, want := range map[string]string{
		`prior auth "token api-key"`:               `prior auth "[скрыто:token]"`,
		`grep -rn secret "password reset-token" .`: `grep -rn secret "[скрыто:token]" .`,
		`tool auth "a reset-token" x`:              `tool auth "[скрыто:token]" x`,
		`tool auth a:reset-token qwe x`:            `tool auth [скрыто:token] [скрыто:token] x`,
	} {
		if got := MaskCommand(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// FuzzMaskCommand: names and signs in any order hide something or nothing, and never break the line.
func FuzzMaskCommand(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	words := []string{"token", "reset-token", "api-key", "auth", "author", "authored-by", "password", "secret", "bearer", "basic",
		"qwe", " ", " ", "=", ":", `"`, "'", `\`, "-", "--", "_", "|", ")", maskMarker, "]", "я"}
	f.Fuzz(func(t *testing.T, picks []byte) {
		if len(picks) > 64 {
			t.Skip("a long line takes the time of many short ones")
		}
		var line strings.Builder
		for _, pick := range picks {
			line.WriteString(words[int(pick)%len(words)])
		}
		MaskCommand(line.String())
	})
}
