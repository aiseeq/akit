package session

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/proc"
)

// ProjectFolder is the name of the folder in ProjectsDir where Claude Code keeps the sessions started in cwd: every
// character other than a Latin letter or digit becomes '-', one above U+FFFF becomes two, as it is two units of UTF-16.
// Different folders may get one name. cwd is taken as a transcript
// has it, with symbolic links resolved. Checked against real folders with names of up to 84 characters.
func ProjectFolder(cwd string) string {
	var b strings.Builder
	for _, r := range cwd {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r > 0xFFFF:
			b.WriteString("--")
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// numberDigits is the length of a ScratchpadNumber.
const numberDigits = 12

// ScratchpadNumber is the name Claude Code gives the temporary folder of the session id: claude-<uid>/s/<number>.
// The ID cannot be told from it.
func ScratchpadNumber(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%0*d", numberDigits, binary.BigEndian.Uint64(sum[:8])%1e12)
}

// Scratchpad is what a path in the temporary directory of Claude Code tells of the session whose folder it is in:
// the Number, or in the older layout, claude-<uid>/<project folder>/<session ID>, the ID and the Project.
type Scratchpad struct {
	Number  string
	ID      string // in lower case
	Project string // the name of a folder in ProjectsDir
}

// Of tells whether the folder is by its name of the session id; another session may have the same Number.
func (s Scratchpad) Of(id string) bool {
	return s.ID != "" && s.ID == strings.ToLower(id) || s.Number != "" && s.Number == ScratchpadNumber(strings.ToLower(id))
}

// ParseScratchpad reads a path that goes through a folder claude-<uid>; false when that tells neither a session nor a
// project. In the older layout a path that is in no session's folder still tells the Project.
func ParseScratchpad(path string) (Scratchpad, bool) {
	pad, _, ok := scratchpadOf(path)
	return pad, ok
}

// scratchpadOf is ParseScratchpad with the folder of the session: the part of the path up to its name, empty when the
// path is in no session's folder.
func scratchpadOf(path string) (pad Scratchpad, folder string, ok bool) {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i, part := range parts {
		uid, ok := strings.CutPrefix(part, "claude-")
		if !ok || !digits(uid) || len(parts) < i+2 {
			continue
		}
		project, name := parts[i+1], ""
		if len(parts) > i+2 {
			name = parts[i+2]
		}
		own := filepath.FromSlash(strings.Join(parts[:min(i+3, len(parts))], "/"))
		switch {
		case project == "s" && len(name) == numberDigits && digits(name):
			return Scratchpad{Number: name}, own, true
		case strings.HasPrefix(project, "-") && IsID(name):
			return Scratchpad{ID: strings.ToLower(name), Project: project}, own, true
		case strings.HasPrefix(project, "-"):
			return Scratchpad{Project: project}, "", true
		}
	}
	return Scratchpad{}, "", false
}

// Scratchpads are the sessions with a transcript or a folder of their own in ProjectsDir, by ScratchpadNumber: a
// session is there more than once when it went on in another project, the last changed one first.
type Scratchpads map[string][]Scratchpad

// ScratchpadCandidates derives numbered scratchpad owners from transcript paths without reading the filesystem,
// the sessions of one number in the order of the paths.
func ScratchpadCandidates(paths []string) Scratchpads {
	pads := Scratchpads{}
	for _, path := range paths {
		id := strings.ToLower(strings.TrimSuffix(filepath.Base(path), ".jsonl"))
		if !IsID(id) {
			continue
		}
		project := filepath.Base(filepath.Dir(path))
		pad := Scratchpad{Number: ScratchpadNumber(id), ID: id, Project: project}
		if !slices.Contains(pads[pad.Number], pad) {
			pads[pad.Number] = append(pads[pad.Number], pad)
		}
	}
	return pads
}

// ReadScratchpads lists the sessions in projects. It reads the names of the files, not the files.
func ReadScratchpads(projects string) (Scratchpads, error) {
	folders, err := projectFolders(projects)
	if err != nil {
		return nil, fmt.Errorf("sessions of the scratchpads: %w", err)
	}
	pads := Scratchpads{}
	for _, folder := range folders {
		entries, err := os.ReadDir(filepath.Join(projects, folder))
		if errors.Is(err, fs.ErrNotExist) { // removed since it was listed
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("sessions of the scratchpads: %w", err)
		}
		for _, entry := range entries {
			name, transcript := strings.CutSuffix(strings.ToLower(entry.Name()), ".jsonl")
			if IsID(name) && (!transcript || !entry.IsDir()) {
				if err := pads.add(projects, Scratchpad{Number: ScratchpadNumber(name), ID: name, Project: folder}); err != nil {
					return nil, fmt.Errorf("sessions of the scratchpads: %w", err)
				}
			}
		}
	}
	return pads, nil
}

// projectFolders are the names of the project folders in projects, symbolic links to folders too.
func projectFolders(projects string) ([]string, error) {
	entries, err := os.ReadDir(projects)
	if err != nil {
		return nil, fmt.Errorf("list the projects: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "-") {
			continue
		}
		folder := entry.IsDir()
		if entry.Type()&fs.ModeSymlink != 0 {
			info, err := os.Stat(filepath.Join(projects, entry.Name()))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("list the projects: %w", err)
			}
			folder = err == nil && info.IsDir()
		}
		if folder {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func (s Scratchpads) add(projects string, pad Scratchpad) error {
	known := s[pad.Number]
	if slices.Contains(known, pad) { // the transcript and the folder of one session
		return nil
	}
	at := len(known)
	if at > 0 {
		first, err := changed(projects, known[0])
		if err != nil {
			return err
		}
		own, err := changed(projects, pad)
		if err != nil {
			return err
		}
		if own.After(first) {
			at = 0
		}
	}
	s[pad.Number] = slices.Insert(known, at, pad)
	return nil
}

// changed is the time of the last change of the transcript, zero without one.
func changed(projects string, pad Scratchpad) (time.Time, error) {
	info, err := os.Stat(filepath.Join(projects, pad.Project, pad.ID+".jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("time of the transcript: %w", err)
	}
	return info.ModTime(), nil
}

// Of tells the session and the project of a path as ParseScratchpad does, and finds them by the number. When no
// session has that number, only the Number is set.
func (s Scratchpads) Of(path string) (Scratchpad, bool) {
	pad, ok := ParseScratchpad(path)
	if known := s[pad.Number]; ok && len(known) > 0 {
		return known[0], true
	}
	return pad, ok
}

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// IsID reports whether s is a UUID, as the session IDs are, in either case of letters.
func IsID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range []byte(s) {
		if dash := i == 8 || i == 13 || i == 18 || i == 23; dash != (r == '-') || !dash && !strings.ContainsRune("0123456789abcdefABCDEF", rune(r)) {
			return false
		}
	}
	return true
}

// projectRoots are the folders of the home whose parts are named for projects: the part of the path below root that is
// the name, and the space the project lives in, when root is one.
var projectRoots = []struct {
	root  string
	part  int
	space string
}{
	{"git", 0, "git"},
	{"work", 0, "work"},
	{".cache/worktrees", 0, ""},
	{"agent-data/ticket", 0, ""},
	{"agent-data/month", 0, ""},
	{".claude/data", 0, ""},
	{"run", 1, ""}, // a copy of the tree for one run on another machine
}

// ProjectInPath is the project a path below home names, by its text alone: the disk is not read, so the path may be of
// another machine. space is "git" or "work" for a path in that folder and empty for the others: worktrees, run copies
// and the folders of data by project. Both are empty when the path names no project.
func ProjectInPath(home, path string) (name, space string) {
	for _, r := range projectRoots {
		rel, ok := strings.CutPrefix(filepath.Clean(path), filepath.Join(home, r.root)+"/")
		if !ok {
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) <= r.part {
			return "", ""
		}
		// a run copy of a worker is named as its scope: its folders are tree, x and the like
		if r.root == "run" && proc.ParseUnitName(parts[0]+".scope").Kind == proc.UnitPCWorker {
			return "", ""
		}
		return parts[r.part], r.space
	}
	return "", ""
}

// ProjectPathForFolder returns the first known path whose encoded folder matches folder.
func ProjectPathForFolder(folder string, paths ...string) (string, bool) {
	for _, path := range paths {
		if ProjectFolder(path) == folder {
			return path, true
		}
	}
	return "", false
}
