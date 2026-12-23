package gitroot

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// MainRoot is the main tree of the repository target is in, the same from any of its worktrees. It is empty outside
// Git and for a repository whose common directory is not a .git folder.
func MainRoot(target string) (string, error) {
	b, err := exec.Command("git", "-C", target, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 128 {
			return "", nil
		}
		return "", fmt.Errorf("git rev-parse in %s: %w", target, err)
	}
	return MainFromCommon(strings.TrimSpace(string(b))), nil
}

// Bare tells whether main, a result of MainRoot, holds a bare repository in its .git and so has no files.
func Bare(main string) (bool, error) {
	bare, err := exec.Command("git", "-C", main, "rev-parse", "--is-bare-repository").Output()
	if err != nil {
		return false, fmt.Errorf("git rev-parse in %s: %w", main, err)
	}
	return strings.TrimSpace(string(bare)) == "true", nil
}

// MainProject leads from a path in a repository to its main tree. root is path itself when there is no such tree with
// files; main is the MainRoot of path.
func MainProject(path string) (root, main string, err error) {
	main, err = MainRoot(path)
	if err != nil || main == "" || main == path {
		return path, main, err
	}
	bare, err := Bare(main)
	if err != nil || bare {
		return path, main, err
	}
	return main, main, nil
}
