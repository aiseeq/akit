package gitroot

import (
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
)

var localEnvVars struct {
	sync.Mutex
	loaded bool
	names  []string
}

// LocalEnvVars returns the environment names Git uses to bind a process to a repository.
func LocalEnvVars() ([]string, error) {
	localEnvVars.Lock()
	defer localEnvVars.Unlock()
	if !localEnvVars.loaded {
		out, err := exec.Command("git", "rev-parse", "--local-env-vars").Output()
		if err != nil {
			return nil, fmt.Errorf("list Git local environment variables: %w", err)
		}
		for name := range strings.FieldsSeq(string(out)) {
			localEnvVars.names = append(localEnvVars.names, name)
		}
		localEnvVars.loaded = true
	}
	return slices.Clone(localEnvVars.names), nil
}

// SameEnvName reports whether a and b name one environment variable on this OS.
func SameEnvName(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Without returns environ without entries named in drop, comparing names according to the current OS.
func Without(environ, drop []string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		match := slices.ContainsFunc(drop, func(candidate string) bool { return SameEnvName(candidate, name) })
		if !match {
			kept = append(kept, entry)
		}
	}
	return kept
}

// CleanLocalEnv removes Git's repository-local variables from environ.
func CleanLocalEnv(environ []string) ([]string, error) {
	names, err := LocalEnvVars()
	if err != nil {
		return nil, err
	}
	return Without(environ, names), nil
}
