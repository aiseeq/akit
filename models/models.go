// Package models reads the user's model files: the list of approved models and the map of task difficulty.
package models

import (
	"bytes"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrEmpty reports a list of approved models without a single model.
var ErrEmpty = errors.New("no approved models")

// Difficulties are the keys of the difficulty map.
var Difficulties = []string{"DO", "HUNT", "ARCH"}

// Model is a line of the approved list.
type Model struct {
	Name string
	// ID is written as in the file: a provider prefix (openai/gpt-x) is kept.
	ID string
	// Key is ID without the provider prefix, see Normalize.
	Key string
	// Line is the line number in the file, from 1.
	Line int
}

// Route is a line of the difficulty map. An empty Model means that the line selects none.
type Route struct {
	Model   string
	Reserve string
	Line    int
}

// ApprovedPath is $MODELS_APPROVED or ~/.config/models/approved.
func ApprovedPath() (string, error) { return userPath("MODELS_APPROVED", "approved") }

// DifficultyPath is $MODELS_DIFFICULTY or ~/.config/models/difficulty.
func DifficultyPath() (string, error) { return userPath("MODELS_DIFFICULTY", "difficulty") }

func userPath(env, name string) (string, error) {
	if p := os.Getenv(env); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("models file %s: %w", name, err)
	}
	return filepath.Join(home, ".config", "models", name), nil
}

// ReadApproved reads the approved list at path, in the order of the file.
func ReadApproved(path string) ([]Model, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("approved models: %w", err)
	}
	return ParseApproved(path, data)
}

// ParseApproved parses lines "<name> <id>"; a # starts a comment. Errors name path and the line.
// A list without models is ErrEmpty.
func ParseApproved(path string, data []byte) ([]Model, error) {
	var list []Model
	for n, fields := range lines(data) {
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s:%d: want \"<name> <id>\", got %q", path, n, strings.Join(fields, " "))
		}
		list = append(list, Model{Name: fields[0], ID: fields[1], Key: Normalize(fields[1]), Line: n})
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%s: %w", path, ErrEmpty)
	}
	return list, nil
}

// FindApprovedByName returns the unique model with name, if present.
func FindApprovedByName(path string, list []Model, name string) (Model, bool, error) {
	var found Model
	ok := false
	for _, model := range list {
		if model.Name != name {
			continue
		}
		if ok {
			return Model{}, false, fmt.Errorf("%s: model %q is ambiguous on lines %d and %d", path, name, found.Line, model.Line)
		}
		found, ok = model, true
	}
	return found, ok, nil
}

// ReadDifficulty reads the difficulty map at path.
func ReadDifficulty(path string) (map[string]Route, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("difficulty map: %w", err)
	}
	return ParseDifficulty(path, data)
}

// ParseDifficulty parses lines "DO|HUNT|ARCH [model [reserve]]"; a # starts a comment. An unknown or
// repeated difficulty is an error with path and the line. Names are not looked up in the approved list.
func ParseDifficulty(path string, data []byte) (map[string]Route, error) {
	routes := map[string]Route{}
	for n, fields := range lines(data) {
		if len(fields) > 3 || !slices.Contains(Difficulties, fields[0]) {
			return nil, fmt.Errorf("%s:%d: want \"%s [model [reserve]]\", got %q", path, n, strings.Join(Difficulties, "|"), strings.Join(fields, " "))
		}
		if first, ok := routes[fields[0]]; ok {
			return nil, fmt.Errorf("%s:%d: %s is already set on line %d", path, n, fields[0], first.Line)
		}
		route := Route{Line: n}
		if len(fields) > 1 {
			route.Model = fields[1]
		}
		if len(fields) > 2 {
			route.Reserve = fields[2]
		}
		routes[fields[0]] = route
	}
	return routes, nil
}

// lines yields the number and the fields of every line that is not blank without its comment.
func lines(data []byte) iter.Seq2[int, []string] {
	return func(yield func(int, []string) bool) {
		n := 0
		for line := range bytes.Lines(data) {
			n++
			line, _, _ = bytes.Cut(line, []byte("#"))
			if fields := strings.Fields(string(line)); len(fields) > 0 && !yield(n, fields) {
				return
			}
		}
	}
}

// Normalize drops the provider prefix of a model id: openai/gpt-x and gpt-x are one model.
func Normalize(id string) string { return id[strings.LastIndexByte(id, '/')+1:] }

// Provider is whose limit a model spends: anthropic, openai, ollama or waibee; "" for an unknown model.
// It takes an id with or without its provider prefix, or a name of the approved list.
func Provider(model string) string {
	model = strings.ToLower(model)
	if prefix, _, ok := strings.Cut(model, "/"); ok {
		switch prefix {
		case "anthropic", "openai", "waibee":
			return prefix
		case "opencode", "ollama":
			return "ollama"
		}
	}
	switch model {
	case "opus":
		return "anthropic"
	case "sol", "luna", "terra", "astra":
		return "openai"
	}
	switch {
	case strings.HasPrefix(model, "claude-"):
		return "anthropic"
	case strings.HasPrefix(model, "gpt-"), strings.HasPrefix(model, "sol-"), strings.HasPrefix(model, "codex-"),
		len(model) > 1 && model[0] == 'o' && model[1] >= '0' && model[1] <= '9':
		return "openai"
	case strings.HasPrefix(model, "deepseek"):
		return "ollama"
	}
	return ""
}
