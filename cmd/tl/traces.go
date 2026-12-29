package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aiseeq/akit/v2/atomicfile"
	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcript"
)

// tracesReport is what tl traces prints; the help describes the fields.
type tracesReport struct {
	Sessions        []tracedSession `json:"sessions"`
	CodexFolders    []string        `json:"codexFolders"`
	Registry        []tracedRecord  `json:"registry"`
	ScratchpadRoots []string        `json:"scratchpadRoots"`
	Errors          []string        `json:"errors"`
}

type tracedSession struct {
	ID         string         `json:"id"`
	Transcript bool           `json:"transcript"`
	Folders    []tracedFolder `json:"folders"`
}

type tracedFolder struct {
	Path      string        `json:"path"`
	Removable bool          `json:"removable"`
	Others    []tracedOther `json:"others"`

	own  bool                 // the folder of the session asked about
	pads []session.Scratchpad // whose it is by its names: the one it was found by and the one it has
}

type tracedOther struct {
	Session string `json:"session"`
	Why     string `json:"why"`
}

type tracedRecord struct {
	SessionID string `json:"sessionId"`
	Pid       int    `json:"pid"`
	State     string `json:"state"`
}

func parseTracesArgs(args []string) (ids, tmp []string, err error) {
	for i := 0; i < len(args); i++ {
		name, val, hasVal := strings.Cut(args[i], "=")
		switch {
		case name == "-h" || name == "--help":
			return nil, nil, errHelp
		case name == "--tmp":
			if !hasVal {
				if i++; i == len(args) {
					return nil, nil, errors.New("--tmp needs a folder")
				}
				val = args[i]
			}
			if !filepath.IsAbs(val) {
				return nil, nil, fmt.Errorf("--tmp %q: an absolute path is needed", val)
			}
			tmp = append(tmp, val)
		case strings.HasPrefix(args[i], "-"):
			return nil, nil, fmt.Errorf("unknown flag %s of traces", name)
		case !session.IsID(args[i]):
			return nil, nil, fmt.Errorf("%q is not a full session ID", args[i])
		default:
			if id := strings.ToLower(args[i]); !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	return ids, tmp, nil
}

// tracesMain runs tl traces. Its output is IDs and paths a program goes on with, so it is not masked.
func tracesMain(args []string, home string, stdout, stderr io.Writer) int {
	ids, tmp, err := parseTracesArgs(args)
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if err != nil {
		printMasked(stderr, fmt.Sprintf("tl: traces: %v\n", err))
		return exitUsage
	}
	report := traces(home, ids, tmp)
	out := json.NewEncoder(stdout)
	out.SetEscapeHTML(false)
	out.SetIndent("", " ")
	if err := out.Encode(report); err != nil {
		printMasked(stderr, fmt.Sprintf("tl: traces: %v\n", err))
		return exitRead
	}
	if len(report.Errors) > 0 {
		printMasked(stderr, fmt.Sprintf("tl: traces: %s\n", strings.Join(report.Errors, "\ntl: traces: ")))
		return exitRead
	}
	return 0
}

// tracer collects the report; lists of it are never nil, so that JSON has [] and not null.
type tracer struct {
	report tracesReport
	live   []string                             // sessions not known to be dead
	works  map[string][]string                  // by live session: the real folders of its ID and those it names
	heard  []string                             // the sessions of the registry and those asked for
	known  session.Scratchpads                  // sessions with a transcript or a folder
	named  map[string][]session.NamedScratchpad // by session: of the live ones and of those asked for
}

func (t *tracer) failed(err error) {
	if err == nil {
		return
	}
	for line := range strings.SplitSeq(err.Error(), "\n") {
		if !slices.Contains(t.report.Errors, line) {
			t.report.Errors = append(t.report.Errors, line)
		}
	}
}

func traces(home string, ids, tmp []string) tracesReport {
	t := tracer{report: tracesReport{
		Sessions: []tracedSession{}, CodexFolders: []string{}, Registry: []tracedRecord{}, ScratchpadRoots: []string{}, Errors: []string{},
	}}
	folders, err := transcript.CodexFolders(home)
	t.failed(err)
	t.report.CodexFolders = append(t.report.CodexFolders, folders...)
	if len(ids) == 0 {
		t.registry(home)
		return t.report
	}
	roots, err := session.ScratchpadRoots(home, tmp...)
	t.failed(err)
	t.report.ScratchpadRoots = append(t.report.ScratchpadRoots, roots...)
	projects := session.ProjectsDir(home)
	t.readNamed(home, projects, ids)
	t.known, err = session.ReadScratchpads(projects)
	t.failed(err)
	t.works = map[string][]string{}
	for _, live := range t.live {
		own, err := session.ScratchpadFolders(roots, live)
		t.failed(err)
		for _, named := range t.named[live] {
			own = append(own, named.Folder)
		}
		for _, path := range own {
			real, err := realFolder(path)
			t.failed(err)
			if real != "" {
				t.works[live] = append(t.works[live], real)
			}
		}
	}
	for _, id := range ids {
		t.session(projects, roots, id)
	}
	if len(t.report.Errors) > 0 { // somebody unseen may be in any folder
		for i := range t.report.Sessions {
			for j := range t.report.Sessions[i].Folders {
				t.report.Sessions[i].Folders[j].Removable = false
			}
		}
	}
	return t.report
}

// readNamed reads the registry and the folders the live sessions and those asked for name. Transcripts of the live ones
// take gigabytes, so what was read stays for the next call; nothing stays of the others, which are asked about to be removed.
func (t *tracer) readNamed(home, projects string, ids []string) {
	var asked, live session.NamedScratchpads
	named, err := asked.Read(projects, ids...)
	t.failed(err)
	t.named = map[string][]session.NamedScratchpad{}
	maps.Copy(t.named, named)

	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}
	path := filepath.Join(state, "akit", "named-scratchpads.json")
	t.failed(readState(path, &live))
	registry := session.ForHome(home)
	records, err := registry.List()
	t.failed(err)
	_, err = live.Read(projects, registry.NotDead(records)...)
	t.failed(err)
	// What a session has written or started meanwhile takes no time to read.
	t.registry(home)
	t.heard = append(t.heard, ids...)
	named, err = live.Read(projects, t.live...)
	t.failed(err)
	maps.Copy(t.named, named)
	if err == nil {
		t.failed(writeState(path, &live))
	}
}

// readState takes what the last call has read. A file that was cut or spoilt only costs a full reading.
func readState(path string, live *session.NamedScratchpads) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("what was read of the transcripts: %w", err)
	}
	if json.Unmarshal(data, live) != nil {
		*live = session.NamedScratchpads{}
	}
	return nil
}

func writeState(path string, live *session.NamedScratchpads) error {
	data, err := json.Marshal(live)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = atomicfile.Write(path, data, 0o600)
	}
	if err != nil {
		return fmt.Errorf("keep what was read of the transcripts: %w", err)
	}
	return nil
}

func (t *tracer) registry(home string) {
	registry := session.ForHome(home)
	records, err := registry.List()
	t.failed(err)
	t.live = registry.NotDead(records)
	for i := range records {
		record := &records[i]
		state := registry.Liveness(record.Pid, record.ProcStart)
		t.report.Registry = append(t.report.Registry, tracedRecord{SessionID: record.SessionID, Pid: record.Pid, State: state.String()})
		if id := strings.ToLower(record.SessionID); session.IsID(id) {
			t.heard = append(t.heard, id)
		} else if state != session.Dead {
			t.failed(fmt.Errorf("registry of sessions: the record of pid %d, which is not dead, has no session ID", record.Pid))
		}
	}
}

func (t *tracer) session(projects string, roots []string, id string) {
	traced := tracedSession{ID: id, Folders: []tracedFolder{}}
	_, err := session.TranscriptPath(projects, id)
	traced.Transcript = err == nil
	if !errors.Is(err, fs.ErrNotExist) {
		t.failed(err)
	}
	own, err := session.ScratchpadFolders(roots, id)
	t.failed(err)
	paths := own
	for _, named := range t.named[id] {
		paths = append(paths, named.Folder)
	}
	for _, path := range paths {
		real, err := realFolder(path)
		t.failed(err)
		if real == "" {
			continue
		}
		at := slices.IndexFunc(traced.Folders, func(f tracedFolder) bool { return f.Path == real })
		if at < 0 {
			at = len(traced.Folders)
			pad := padOf(real)
			traced.Folders = append(traced.Folders, tracedFolder{Path: real, own: pad.Of(id), pads: []session.Scratchpad{pad}})
		}
		if folder := &traced.Folders[at]; !slices.Contains(folder.pads, padOf(path)) { // a link by the name of another session
			folder.pads = append(folder.pads, padOf(path))
		}
	}
	for i := range traced.Folders {
		folder := &traced.Folders[i]
		folder.Others = t.others(id, folder)
		folder.Removable = folder.own && len(folder.Others) == 0
	}
	t.report.Sessions = append(t.report.Sessions, traced)
}

// padOf tells by the name of a folder, wherever it is, whose temporary folder it is.
func padOf(folder string) session.Scratchpad {
	name := strings.ToLower(filepath.Base(folder))
	if session.IsID(name) {
		return session.Scratchpad{ID: name}
	}
	return session.Scratchpad{Number: name}
}

// others are the sessions but id that the folder belongs to or that work in it.
func (t *tracer) others(id string, folder *tracedFolder) []tracedOther {
	others := []tracedOther{}
	add := func(other, why string) {
		if entry := (tracedOther{Session: other, Why: why}); other != id && !slices.Contains(others, entry) {
			others = append(others, entry)
		}
	}
	for _, pad := range folder.pads {
		why := "owner"
		if pad.Number != "" && pad.Of(id) {
			why = "same-number"
		}
		for _, known := range t.known[pad.Number] {
			add(known.ID, why)
		}
		for _, heard := range t.heard { // it may have no transcript yet or no more
			if pad.Of(heard) {
				add(heard, why)
			}
		}
		if pad.ID != "" {
			add(pad.ID, why)
		}
	}
	for _, live := range t.live {
		if slices.ContainsFunc(t.works[live], func(work string) bool { return work == folder.Path || strings.HasPrefix(work, folder.Path+"/") }) {
			add(live, "works-here")
		}
	}
	return others
}

// realFolder is the folder with symbolic links resolved, empty when there is none.
func realFolder(path string) (string, error) {
	folder, err := filepath.EvalSymlinks(path)
	var info os.FileInfo
	if err == nil {
		info, err = os.Stat(folder)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("temporary folder: %w", err)
	case !info.IsDir():
		return "", nil
	}
	return folder, nil
}
