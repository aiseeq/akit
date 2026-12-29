package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/aiseeq/akit/v2/grown"
)

// tempDirVariable is the variable that moves the temporary directory of Claude Code from /tmp.
const tempDirVariable = "CLAUDE_CODE_TMPDIR"

// ScratchpadRoots are the existing folders claude-<uid> of this user where Claude Code keeps the temporary folders of
// sessions: in the given directories, in CLAUDE_CODE_TMPDIR of the environment and of ~/.claude/settings.json, and in
// /tmp. The paths have symbolic links resolved and no two are of one folder.
func ScratchpadRoots(home string, dirs ...string) ([]string, error) {
	dirs = append(slices.Clone(dirs), os.Getenv(tempDirVariable))
	var errs []error
	var settings struct {
		Env map[string]string `json:"env"`
	}
	data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err == nil {
		err = json.Unmarshal(data, &settings)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("temporary directory in the settings: %w", err))
	}
	dirs = append(dirs, settings.Env[tempDirVariable], "/tmp")
	var roots []string
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if !filepath.IsAbs(dir) { // each session takes it from its own working directory
			errs = append(errs, fmt.Errorf("temporary directory %q: not an absolute path", dir))
			continue
		}
		root, err := filepath.EvalSymlinks(filepath.Join(dir, "claude-"+strconv.Itoa(os.Getuid())))
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("temporary directory: %w", err))
			}
			continue
		}
		if !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	return roots, errors.Join(errs...)
}

// ScratchpadFolders are the paths of the existing temporary folders under roots (ScratchpadRoots) that the ID of a session tells:
// s/<number>, which may be of another session with that number, and <project folder>/<ID> of the older layout.
func ScratchpadFolders(roots []string, id string) ([]string, error) {
	id = strings.ToLower(id)
	var folders []string
	var errs []error
	add := func(folder string) {
		info, err := os.Stat(folder)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("temporary folder: %w", err))
		}
		if err == nil && info.IsDir() {
			folders = append(folders, folder)
		}
	}
	for _, root := range roots {
		add(filepath.Join(root, "s", ScratchpadNumber(id)))
		entries, err := os.ReadDir(root)
		if err != nil {
			errs = append(errs, fmt.Errorf("temporary folders: %w", err))
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), "-") { // a link to a folder too
				add(filepath.Join(root, entry.Name(), id))
			}
		}
	}
	return folders, errors.Join(errs...)
}

// NamedScratchpad is a temporary folder a transcript names as the one its session works in.
type NamedScratchpad struct {
	Scratchpad
	// Folder is the folder of the session as the transcript has it: .../s/<number> or .../<project folder>/<ID>.
	Folder string
}

// scratchpadDirectoryRE finds the record in which a session names its scratchpad.
var scratchpadDirectoryRE = regexp.MustCompile(`"scratchpadDirectory"\s*:\s*("(?:[^"\\\n]|\\.)*")`)

// namedOverlap covers a record split between two reads: a path is at most PATH_MAX.
const namedOverlap = 4096 + 64

// NamedScratchpads reads the temporary folders sessions name in their transcripts and in those of their subagents: a
// fork goes on working in the folder of its parent, which its ID does not tell. It remembers what the last Read has
// read, so the next one takes only what the transcripts have grown by; as JSON it keeps that between processes.
// Transcripts the last Read did not ask for are forgotten. The zero value is ready; it is not for concurrent use.
type NamedScratchpads struct {
	// Before, when set, is called before each transcript is read; its error stops Read and is returned.
	Before func() error

	files map[string]*namedFile
}

type namedFile struct {
	Mark grown.Mark        `json:"mark"`
	Pads []NamedScratchpad `json:"pads"`
}

// namedVersion changes with what is looked for in the transcripts: what another version has read does not count.
const namedVersion = 2

type namedState struct {
	Version int                   `json:"version"`
	Files   map[string]*namedFile `json:"files"`
}

// MarshalJSON writes what has been read.
func (n *NamedScratchpads) MarshalJSON() ([]byte, error) {
	return json.Marshal(namedState{namedVersion, n.files})
}

// UnmarshalJSON takes what MarshalJSON has written; what another version has written is left out.
func (n *NamedScratchpads) UnmarshalJSON(data []byte) error {
	var state namedState
	if err := json.Unmarshal(data, &state); err != nil {
		return fmt.Errorf("scratchpads named in transcripts: %w", err)
	}
	n.files = nil
	if state.Version == namedVersion {
		n.files = state.Files
	}
	return nil
}

// Read returns the folders by the session ID in lower case, each folder once. A session without a transcript names
// none; that is not an error.
func (n *NamedScratchpads) Read(projects string, ids ...string) (map[string][]NamedScratchpad, error) {
	folders, err := projectFolders(projects)
	if err != nil {
		return nil, fmt.Errorf("scratchpads named in transcripts: %w", err)
	}
	before := n.files
	n.files = make(map[string]*namedFile, len(before))
	named := make(map[string][]NamedScratchpad, len(ids))
	for _, id := range ids {
		if !IsID(id) {
			return nil, fmt.Errorf("scratchpads named in transcripts: %q is no session ID", id)
		}
		id = strings.ToLower(id)
		var paths []string
		for _, folder := range folders {
			found, err := sessionTranscripts(filepath.Join(projects, folder), id)
			if err != nil {
				return nil, err
			}
			paths = append(paths, found...)
		}
		for _, path := range paths {
			pads, err := n.file(path, before[path])
			if err != nil {
				return nil, fmt.Errorf("scratchpads named in transcripts: %w", err)
			}
			for _, pad := range pads {
				if !slices.Contains(named[id], pad) {
					named[id] = append(named[id], pad)
				}
			}
		}
	}
	return named, nil
}

// sessionTranscripts are the paths in a project folder of the transcript of a session, which may be absent, and of its subagents.
func sessionTranscripts(folder, id string) ([]string, error) {
	paths := []string{filepath.Join(folder, id+".jsonl")}
	subagents := filepath.Join(folder, id, "subagents")
	entries, err := os.ReadDir(subagents)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("transcripts of subagents: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jsonl") {
			paths = append(paths, filepath.Join(subagents, entry.Name()))
		}
	}
	return paths, nil
}

// file reads what path has grown by since known was read and returns all the folders it names.
func (n *NamedScratchpads) file(path string, known *namedFile) (pads []NamedScratchpad, err error) {
	if n.Before != nil {
		if err := n.Before(); err != nil {
			return nil, err
		}
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open the transcript: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if known != nil {
		state, err := known.Mark.Check(f)
		if err != nil {
			return nil, fmt.Errorf("compare the transcript: %w", err)
		}
		if state == grown.Rewritten || state == grown.Another {
			known = nil
		}
	}
	if known == nil {
		known = &namedFile{}
	}
	end, err := known.scan(f)
	if err != nil {
		return nil, err
	}
	if known.Mark, err = grown.Of(f, end); err != nil { // cut while it was read
		return nil, fmt.Errorf("mark the transcript: %w", err)
	}
	n.files[path] = known // not after an error: the next Read takes the whole file
	return known.Pads, nil
}

// scan reads f from where the last scan ended and tells where this one did.
func (n *namedFile) scan(f *os.File) (end int64, err error) {
	info, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("size of the transcript: %w", err)
	}
	if info.Size() <= n.Mark.End {
		return n.Mark.End, nil
	}
	end = max(0, n.Mark.End-namedOverlap)
	if _, err := f.Seek(end, io.SeekStart); err != nil {
		return 0, fmt.Errorf("transcript: %w", err)
	}
	buf, kept := make([]byte, 1<<20), 0
	for {
		got, err := f.Read(buf[kept:])
		end += int64(got)
		data := buf[:kept+got]
		for _, match := range scratchpadDirectoryRE.FindAllSubmatch(data, -1) {
			var path string
			if err := json.Unmarshal(match[1], &path); err != nil {
				return 0, fmt.Errorf("a scratchpad in the transcript: %w", err)
			}
			n.add(path)
		}
		if errors.Is(err, io.EOF) {
			return end, nil
		}
		if err != nil {
			return 0, fmt.Errorf("read the transcript: %w", err)
		}
		kept = copy(buf, data[max(0, len(data)-namedOverlap):])
	}
}

func (n *namedFile) add(path string) {
	pad, folder, ok := scratchpadOf(path)
	if named := (NamedScratchpad{pad, folder}); ok && folder != "" && !slices.Contains(n.Pads, named) {
		n.Pads = append(n.Pads, named)
	}
}
