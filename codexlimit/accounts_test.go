package codexlimit

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aiseeq/akit/v2/transcript"
)

func TestAccounts(t *testing.T) {
	home := t.TempDir()
	at := func(name, dir string) Account {
		return Account{Name: name, Home: filepath.Join(home, dir), Auth: filepath.Join(home, dir, "auth.json")}
	}
	check := func(want ...Account) {
		t.Helper()
		if got, err := Accounts(home); err != nil || !slices.Equal(got, want) {
			t.Fatalf("Accounts = %+v, %v; want %+v", got, err, want)
		}
	}
	// a folder nobody has named, a copy of a login for one, is not a login
	if err := os.Mkdir(filepath.Join(home, ".codex-copy"), 0o700); err != nil {
		t.Fatal(err)
	}
	check(at(DefaultAccount, ".codex"))

	file := transcript.CodexRootsFile(home)
	write := func(text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("~/.codex/sessions\n~/.codex-zeta/sessions # second\n~/.codex-alpha/sessions\n" +
		"~/.codex-*/sessions\n~/.codex-/sessions\n~/.codexical/sessions\n~/.codex-beta/archive\n~/bench/.codex-run/sessions\n/srv/.codex-other/sessions\n")
	check(at(DefaultAccount, ".codex"), at("zeta", ".codex-zeta"), at("alpha", ".codex-alpha"))

	write("~/.codex/sessions\n~/.codex/sessions\n")
	check(at(DefaultAccount, ".codex"))
	write("~/.codex/sessions\n~/.codex-" + DefaultAccount + "/sessions\n")
	if got, err := Accounts(home); err == nil || !slices.Equal(got, []Account{at(DefaultAccount, ".codex")}) {
		t.Errorf("two folders of one name: %+v, %v; want the error and the first", got, err)
	}
	write("sessions\n~/.codex/sessions\n")
	if got, err := Accounts(home); err == nil || !slices.Equal(got, []Account{at(DefaultAccount, ".codex")}) {
		t.Errorf("a wrong line: %+v, %v; want the error and the other login", got, err)
	}
}
