package secretmask

import (
	"strings"
	"testing"
)

// "pass" closing a longer word (bypass, compass) is no password key; the key
// itself and options like --pass and --db-pass still hide their value.
func TestPassAsWordSuffixIsNoKey(t *testing.T) {
	for _, line := range []string{"bypass: grep -q z", "compass: grep -q w"} {
		if got, _ := Mask(line); got != line {
			t.Errorf("Mask(%q) = %q, want unchanged", line, got)
		}
	}
	for _, line := range []string{"password: hunter2xyz", "pass: hunter2xyz", `"pass": "hunter2xyz"`, "x pass=hunter2xyz", "DB_PASS=hunter2xyz", "tool --pass hunter2xyz", "tool --db-pass hunter2xyz"} {
		if got, _ := Mask(line); strings.Contains(got, "hunter2xyz") {
			t.Errorf("Mask(%q) = %q, want the value hidden", line, got)
		}
	}
}

// "pass:" inside a sentence before a plain word ("the first binding pass: read it
// through") and before a Russian word is prose, not a password; a config key, an
// assignment and an option keep their value hidden.
func TestPassInProseIsNoKey(t *testing.T) {
	for _, line := range []string{
		"- `Plasmoid.configuration.*` is empty on the first binding pass: read it through properties with a fallback, or the sensors bind to `undefined` for good (0 °C).",
		"(id в обратных кавычках: без них маска секретов прячет «…-pass: слово» как пароль)",
		"the second pass: check every link",
	} {
		if got, _ := Mask(line); got != line {
			t.Errorf("Mask(%q) = %q, want unchanged", line, got)
		}
	}
	for _, line := range []string{
		"pass: hunter2xY9", "  pass: hunter2xY9", "db:\n  pass: hunter\n", "first pass: hunter2xY9 here",
		"x pass=hunter rest", "tool --pass hunter more", "pass: hunter",
		"pass: hunter ok", "x pass: hunter", "x pass:hunter ok", `x pass: "hunter" ok`, "x Pass: hunter ok", "x pass:  hunter ok", "сеть pass: hunter ok", "- pass: hunter ok", "user: root, pass: hunter ok", "| root | pass: hunter ok |",
	} {
		if got, _ := Mask(line); strings.Contains(got, "hunter") {
			t.Errorf("Mask(%q) = %q, want the value hidden", line, got)
		}
	}
}

func TestPassAtEndOfIdentifierIsNoKey(t *testing.T) {
	line := "- audit-outcome-claude-md-shrink-pass: FAIL MED хронический, тикет x - y"
	if got, found := Mask(line); got != line || found["password"] != 0 {
		t.Errorf("Mask(%q) = %q (%v), want unchanged", line, got, found)
	}
	for _, line := range []string{
		"DB_PASS: s3cret",
		"smtp_pass: s3cret",
		"mysql-pass: s3cret",
		`REDIS_PASS: "s3cret"`,
		"foo_pass: worker",
		"my-db-pass: hunter2",
		"pass: x",
		"password: x",
		"db pass: hunter2",
	} {
		if got, found := Mask(line); !strings.Contains(got, "[скрыто:password]") || found["password"] != 1 {
			t.Errorf("Mask(%q) = %q (%v), want password masked once", line, got, found)
		}
	}
	for _, line := range []string{
		"my-pass: FAIL MED x",
		"My-db-pass: FAIL MED x",
		"audit-outcome-pass: worker",
		"audit-outcome-pass: failure MED x",
		"audit-outcome-pass: FAILURE MED x",
	} {
		if got, found := Mask(line); !strings.Contains(got, "[скрыто:password]") || found["password"] != 1 {
			t.Errorf("Mask(%q) = %q (%v), want password masked once", line, got, found)
		}
	}
}

// A Russian value after pass is prose only in a sentence and only as letters:
// a config key, a list item, a table cell and a word with digits stay hidden.
func TestPassRussianValueHiddenOutsideProse(t *testing.T) {
	for _, line := range []string{
		"pass: Москва2024", "  pass: Москва2024", "PASS: Москва2024", "- pass: Москва2024", "--pass: Москва2024", "pass: секрет",
		"| root | pass: Москва2024 |", "user: root, pass: Москва", "db:\n  user: root\n  pass: Москва2024\n  host: x\n",
		"x pass: Москва2024 ok", `x pass: "Москва" ok`, "пароль от сети pass: Москва2024", "user: admin pass: Москва",
	} {
		if got, _ := Mask(line); strings.Contains(got, "Москва") || strings.Contains(got, "секрет") {
			t.Errorf("Mask(%q) = %q, want the value hidden", line, got)
		}
	}
}

// A quoted value after a status-slug label is hidden whole, as without the slug rule: only the bare status word of
// a ticket line is left in place, the rest of the line is masked as before.
func TestStatusSlugQuotedValueHidden(t *testing.T) {
	for _, line := range []string{`my-db-pass: "PASS xY9secret"`, `prod-db-pass: 'FAIL s3cr3tq'`} {
		if got, _ := Mask(line); strings.Contains(got, "xY9secret") || strings.Contains(got, "s3cr3tq") {
			t.Errorf("Mask(%q) = %q, want the quoted value hidden", line, got)
		}
	}
}

// The status-slug rule needs the colon: after = the status word is hidden as before.
func TestStatusSlugNeedsColon(t *testing.T) {
	for _, line := range []string{"audit-db-pass=FAIL", "audit-db-pass=FAIL more"} {
		if got, _ := Mask(line); strings.Contains(got, "FAIL") {
			t.Errorf("Mask(%q) = %q, want FAIL hidden", line, got)
		}
	}
}
