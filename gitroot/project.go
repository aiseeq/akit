package gitroot

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// revParse asks git about dir itself: the variables that tie the process to another repository are not passed on. The
// settings of the environment are: safe.directory among them lets git read the repository of another owner.
func revParse(dir string, args ...string) (string, error) {
	names, err := LocalEnvVars()
	if err != nil {
		return "", err
	}
	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return name == "GIT_CONFIG_COUNT" || name == "GIT_CONFIG_PARAMETERS"
	})
	cmd := exec.Command("git", append([]string{"-C", dir, "rev-parse"}, args...)...)
	cmd.Env = Without(os.Environ(), names)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse in %s: %w", dir, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// MainRoot is the main tree of the repository target is in, the same from any of its worktrees. It is empty outside
// Git and for a repository whose common directory is not a .git folder.
func MainRoot(target string) (string, error) {
	common, err := revParse(target, "--path-format=absolute", "--git-common-dir")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 128 {
			return "", nil
		}
		return "", err
	}
	return MainFromCommon(common), nil
}

// Bare tells whether main, a result of MainRoot, holds a bare repository in its .git and so has no files.
func Bare(main string) (bool, error) {
	bare, err := revParse(main, "--is-bare-repository")
	return bare == "true", err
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
