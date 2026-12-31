// Package statedir resolves the user's state directory.
package statedir

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
)

// ForHome is $XDG_STATE_HOME, or the state folder of home without it.
func ForHome(home string) string {
	return cmp.Or(os.Getenv("XDG_STATE_HOME"), filepath.Join(home, ".local", "state"))
}

// Default is ForHome of the current user.
func Default() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil && os.Getenv("XDG_STATE_HOME") == "" {
		return "", fmt.Errorf("state directory: %w", err)
	}
	return ForHome(home), nil
}
