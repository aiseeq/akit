package codexlimit

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAccounts(t *testing.T) {
	home := t.TempDir()
	for _, dir := range []string{".codex-zeta", ".codex-alpha", ".codexical", ".codex-"} {
		if err := os.Mkdir(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".codex-notes"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := func(name, dir string) Account {
		return Account{Name: name, Home: filepath.Join(home, dir), Auth: filepath.Join(home, dir, "auth.json")}
	}
	want := []Account{at(DefaultAccount, ".codex"), at("alpha", ".codex-alpha"), at("zeta", ".codex-zeta")}
	if got, err := Accounts(home); err != nil || !slices.Equal(got, want) {
		t.Fatalf("Accounts = %+v, %v; want %+v", got, err, want)
	}
	if _, err := Accounts(filepath.Join(home, "missing")); err == nil {
		t.Error("a home that does not read gives no error")
	}
}
