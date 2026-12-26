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

func TestMaskCommandLeavesOrdinaryCommandsAndIsIdempotent(t *testing.T) {
	for _, in := range []string{
		"bash -c 'while :; do :; done'",
		"tar -cf a.tar dir",
		"until grep -q DONE out.txt; do sleep 60; done",
		"secret add x",
		"kubectl get secret name",
		"token --help",
		"password",
		"password password password",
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
