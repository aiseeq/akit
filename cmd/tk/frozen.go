package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/aiseeq/akit/v2/frozen"
	sessions "github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/sessionname"
)

// frozenRefusal says why work of the project is not given to who, or "" when it
// may be. A frozen project is worked on only by its running master.
func frozenRefusal(project, who string, errout io.Writer) (string, error) {
	if project == "" {
		return "", nil
	}
	files, err := readFrozenFiles()
	if err != nil {
		return "", err
	}
	return files.refusal(project, who, errout)
}

// frozenFiles are the frozen list and the session names table, read once per
// command. A table that cannot be read matters only where a name is needed.
type frozenFiles struct {
	home, listPath, list string
	namesPath, names     string
	namesErr             error
}

func readFrozenFiles() (frozenFiles, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return frozenFiles{}, fmt.Errorf("determine frozen list home: %w", err)
	}
	files := frozenFiles{home: home, listPath: frozen.Path(home), namesPath: filepath.Join(home, sessionname.File)}
	list, err := os.ReadFile(files.listPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return frozenFiles{}, fmt.Errorf("read frozen list: %w", err)
	}
	files.list = string(list)
	names, err := os.ReadFile(files.namesPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		files.namesErr = err
	}
	files.names = string(names)
	return files, nil
}

func (f frozenFiles) refusal(project, who string, errout io.Writer) (string, error) {
	if f.list == "" {
		return "", nil
	}
	home, path := f.home, f.listPath
	want, err := normalizedRoot(project)
	if err != nil {
		return "", fmt.Errorf("resolve project %s: %w", project, err)
	}
	list := frozen.NewList(f.list, home, path)
	result, err := list.Frozen(project)
	if err != nil {
		return "", err
	}
	for _, problem := range result.Problems {
		if result.Frozen && problem.Number >= result.Line {
			continue
		}
		fmt.Fprintf(errout, "tk: %s:%d: line ignored: %v\n", path, problem.Number, problem.Err)
	}
	if result.IncompleteLine != 0 {
		fmt.Fprintf(errout, "tk: %s:%d: incomplete line, the project stays frozen\n", path, result.IncompleteLine)
	}
	if result.Frozen {
		master, err := f.masterName(want)
		if err != nil {
			return "", err
		}
		if master == "" {
			return fmt.Sprintf("project %s is frozen (%s): no session owns this project", filepath.Base(want), result.Reason), nil
		}
		if liveMaster(home, who, master, errout) {
			return "", nil
		}
		return fmt.Sprintf("project %s is frozen (%s): only its running %s takes work here", filepath.Base(want), result.Reason, master), nil
	}
	return "", nil
}

// frozenLineNames: the line lists the project want. A listed folder that does
// not exist names nothing; an error is about this line only, so the caller goes
// on to the others.
var frozenLineNames = frozen.LineNames

func (f frozenFiles) table() (map[string]string, error) {
	if f.namesErr != nil {
		return nil, fmt.Errorf("read session names: %w", f.namesErr)
	}
	return sessionname.Parse(strings.NewReader(f.names), f.namesPath, f.home)
}

// executorProject is the folder of the session whose queue it goes on with: current when it is one of them, else the
// first one that has tickets, else the first one.
func (f frozenFiles) executorProject(executor, current string, errout io.Writer) (string, bool, error) {
	table, err := f.table()
	if err != nil {
		// The hint is advice after the ticket is closed: an unreadable table leaves the folder convention, and says so.
		fmt.Fprintf(errout, "tk: next ticket: session names unreadable, project by folder only: %v\n", err)
	}
	projects, err := sessionname.Dirs(executor, f.home, table)
	if err != nil {
		return "", false, err
	}
	found := ""
	for _, project := range projects {
		resolved, err := normalizedRoot(project)
		if err != nil {
			return "", false, err
		}
		if resolved == current {
			return current, true, nil
		}
		info, err := os.Stat(filepath.Join(project, "docs", "tasks"))
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return "", false, fmt.Errorf("inspect project %s: %w", project, err)
		}
		if found == "" && err == nil && info.IsDir() {
			found = resolved
		}
	}
	if found == "" && len(projects) > 0 {
		found, err = normalizedRoot(projects[0])
	}
	return found, found != "", err
}

// masterName is the session that owns the project, empty when none does. A table that exists but cannot be read is an
// error: another name would admit the wrong session.
func (f frozenFiles) masterName(want string) (string, error) {
	table, err := f.table()
	if err != nil {
		return "", err
	}
	return sessionname.For(want, f.home, table), nil
}

// matchedMaster is the session that work in progress is matched to: the owner, and where none is known, or the table is
// not readable, the name the folder would give. The error tells of the table; the name is there with it.
func (f frozenFiles) matchedMaster(want string) (string, error) {
	master, err := f.masterName(want)
	return cmp.Or(master, sessionname.For(want, f.home, nil), sessionname.Folder(filepath.Base(want))), err
}

func liveMaster(home, who, master string, errout io.Writer) bool {
	if !strings.EqualFold(who, master) {
		return false
	}
	alive, err := sessions.ForHome(home).Alive()
	for name := range alive {
		if strings.EqualFold(name, master) {
			return true
		}
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: session registry: %v\n", err)
	}
	return false
}
