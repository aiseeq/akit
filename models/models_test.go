package models

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseApproved(t *testing.T) {
	got, err := ParseApproved("list", []byte("# header\n\nalpha vendor/alpha-1\r\n  beta\tbeta-2 # note\n#gamma gamma-3\ndelta a/b/delta-4"))
	want := []Model{
		{Name: "alpha", ID: "vendor/alpha-1", Key: "alpha-1", Line: 3},
		{Name: "beta", ID: "beta-2", Key: "beta-2", Line: 4},
		{Name: "delta", ID: "a/b/delta-4", Key: "delta-4", Line: 6},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestFindApprovedByName(t *testing.T) {
	list, err := ParseApproved("approved", []byte("luna gpt-test-first\nsol gpt-test-second\nluna gpt-test-third\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := FindApprovedByName("approved", list, "luna"); found || err == nil ||
		err.Error() != `approved: model "luna" is ambiguous on lines 1 and 3` {
		t.Fatalf("duplicate name: found=%v, err=%v", found, err)
	}
	model, found, err := FindApprovedByName("approved", list, "sol")
	if err != nil || !found || model.ID != "gpt-test-second" || model.Line != 2 {
		t.Fatalf("unique name: model=%+v, found=%v, err=%v", model, found, err)
	}
	model, found, err = FindApprovedByName("approved", list, "missing")
	if err != nil || found || model != (Model{}) {
		t.Fatalf("missing name: model=%+v, found=%v, err=%v", model, found, err)
	}
	if got := list[2].Key; got != "gpt-test-third" || list[2].ID != "gpt-test-third" {
		t.Errorf("second luna ID was not retained for ID lookup: %+v", list[2])
	}
}

func TestParseApprovedRefuses(t *testing.T) {
	for data, want := range map[string]string{
		"a b\n\nlone\n":     `list:3: want "<name> <id>", got "lone"`,
		"a b\na b c # d\n":  `list:2: want "<name> <id>", got "a b c"`,
		"alpha #alpha-1\n":  `list:1: want "<name> <id>", got "alpha"`,
		"":                  "list: no approved models",
		"# only comments\n": "list: no approved models",
	} {
		got, err := ParseApproved("list", []byte(data))
		if err == nil || err.Error() != want || got != nil {
			t.Errorf("%q: got %+v, %v", data, got, err)
		}
		if empty := strings.HasSuffix(want, "no approved models"); errors.Is(err, ErrEmpty) != empty {
			t.Errorf("%q: ErrEmpty is %v", data, !empty)
		}
	}
}

func TestParseDifficulty(t *testing.T) {
	got, err := ParseDifficulty("map", []byte("# header\nDO alpha\nHUNT beta gamma # reserve\n\nARCH # none yet\n"))
	want := map[string]Route{
		"DO":   {Model: "alpha", Line: 2},
		"HUNT": {Model: "beta", Reserve: "gamma", Line: 3},
		"ARCH": {Line: 5},
	}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got, err := ParseDifficulty("map", nil); err != nil || len(got) != 0 {
		t.Fatalf("empty map: %+v, %v", got, err)
	}
	for data, want := range map[string]string{
		"DO a\n# x\nDO b\n": "map:3: DO is already set on line 1",
		"DO a b c\n":        `map:1: want "DO|HUNT|ARCH [model [reserve]]", got "DO a b c"`,
		"\nEASY a\n":        `map:2: want "DO|HUNT|ARCH [model [reserve]]", got "EASY a"`,
	} {
		if got, err := ParseDifficulty("map", []byte(data)); err == nil || err.Error() != want || got != nil {
			t.Errorf("%q: got %+v, %v", data, got, err)
		}
	}
}

func TestPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, c := range []struct {
		env, name string
		path      func() (string, error)
	}{{"MODELS_APPROVED", "approved", ApprovedPath}, {"MODELS_DIFFICULTY", "difficulty", DifficultyPath}} {
		t.Setenv(c.env, "")
		if got, err := c.path(); err != nil || got != filepath.Join(home, ".config/models", c.name) {
			t.Errorf("%s default: %q, %v", c.name, got, err)
		}
		t.Setenv(c.env, "/other/file")
		if got, err := c.path(); err != nil || got != "/other/file" {
			t.Errorf("%s from %s: %q, %v", c.name, c.env, got, err)
		}
	}
}

func TestReadFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models")
	if _, err := ReadApproved(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing list: %v", err)
	}
	if _, err := ReadDifficulty(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing map: %v", err)
	}
	if err := os.WriteFile(path, []byte("DO alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadApproved(path); err != nil || len(got) != 1 || got[0].ID != "alpha" {
		t.Errorf("list: %+v, %v", got, err)
	}
	if got, err := ReadDifficulty(path); err != nil || got["DO"].Model != "alpha" {
		t.Errorf("map: %+v, %v", got, err)
	}
}

func TestProvider(t *testing.T) {
	for model, want := range map[string]string{
		"anthropic/claude-x": "anthropic", "claude-x": "anthropic", "opus": "anthropic", "Opus": "anthropic",
		"openai/gpt-test-model": "openai", "gpt-test-model": "openai", "sol-9": "openai",
		"codex-mini": "openai", "o9": "openai", "o9-mini": "openai", "o": "", "o-mini": "",
		"sol": "openai", "luna": "openai", "terra": "openai", "astra": "openai",
		"ollama/any": "ollama", "opencode/any": "ollama", "deepseek": "ollama", "deepseek-v9": "ollama", "deepseek/v9": "ollama",
		"waibee/deepseek/v9": "waibee", "waibee/gpt-test-model": "waibee",
		"": "", "other": "", "other/gpt-test-model": "", "solar": "", "codex": "",
	} {
		if got := Provider(model); got != want {
			t.Errorf("Provider(%q) = %q, want %q", model, got, want)
		}
	}
}
