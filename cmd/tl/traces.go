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

	own bool
	pad session.Scratchpad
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
	known  session.Scratchpads                  // sessions with a transcript or a folder
	named  map[string][]session.NamedScratchpad // by session: of the live ones and of those asked for
}

func (t *tracer) failed(err error) {
	if err != nil {
		t.report.Errors = append(t.report.Errors, strings.Split(err.Error(), "\n")...)
	}
}

func traces(home string, ids, tmp []string) tracesReport {
	t := tracer{report: tracesReport{
		Sessions: []tracedSession{}, CodexFolders: []string{}, Registry: []tracedRecord{}, ScratchpadRoots: []string{}, Errors: []string{},
	}}
	folders, err := transcript.CodexFolders(home)
	t.failed(err)
	t.report.CodexFolders = append(t.report.CodexFolders, folders...)
	t.registry(home)
	if len(ids) == 0 {
		return t.report
	}
	roots, err := session.ScratchpadRoots(home, tmp...)
	t.failed(err)
	t.report.ScratchpadRoots = append(t.report.ScratchpadRoots, roots...)
	projects := session.ProjectsDir(home)
	t.known, err = session.ReadScratchpads(projects)
	t.failed(err)
	t.readNamed(home, projects, ids)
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

// readNamed reads the folders the live sessions and those asked for name. Transcripts of the live ones take gigabytes, so
// what was read stays for the next call; nothing stays of the others, which are asked about to be removed.
func (t *tracer) readNamed(home, projects string, ids []string) {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}
	path := filepath.Join(state, "akit", "named-scratchpads.json")
	var live, asked session.NamedScratchpads
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &live)
	}
	if err != nil { //nolint:silent-error-handling,fallback-return // No file yet or a broken one costs a full reading; the write below replaces it or tells why not.
		live = session.NamedScratchpads{}
	}
	named, err := live.Read(projects, t.live...)
	t.failed(err)
	t.named = map[string][]session.NamedScratchpad{}
	maps.Copy(t.named, named)
	if err == nil {
		t.failed(writeState(path, &live))
	}
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(t.live, id) })
	named, err = asked.Read(projects, ids...)
	t.failed(err)
	maps.Copy(t.named, named)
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
	for i := range records {
		record := &records[i]
		state := registry.Liveness(record.Pid, record.ProcStart)
		t.report.Registry = append(t.report.Registry, tracedRecord{SessionID: record.SessionID, Pid: record.Pid, State: state.String()})
		switch id := strings.ToLower(record.SessionID); {
		case state == session.Dead || slices.Contains(t.live, id):
		case session.IsID(id):
			t.live = append(t.live, id)
		default:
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
	for _, path := range own {
		pad := session.Scratchpad{ID: id}
		if filepath.Base(path) == session.ScratchpadNumber(id) {
			pad = session.Scratchpad{Number: filepath.Base(path)}
		}
		traced.Folders = append(traced.Folders, tracedFolder{Path: path, own: true, pad: pad})
	}
	for _, named := range t.named[id] {
		path := t.existing(named.Folder)
		if path == "" || slices.ContainsFunc(traced.Folders, func(f tracedFolder) bool { return f.Path == path }) {
			continue
		}
		mine := named.ID == id || named.Number == session.ScratchpadNumber(id)
		traced.Folders = append(traced.Folders, tracedFolder{Path: path, own: mine, pad: named.Scratchpad})
	}
	for i := range traced.Folders {
		folder := &traced.Folders[i]
		folder.Others = t.others(id, folder)
		folder.Removable = folder.own && len(folder.Others) == 0
	}
	t.report.Sessions = append(t.report.Sessions, traced)
}

// others are the sessions but id that the folder belongs to or that work in it.
func (t *tracer) others(id string, folder *tracedFolder) []tracedOther {
	others := []tracedOther{}
	add := func(other, why string) {
		if entry := (tracedOther{Session: other, Why: why}); other != id && !slices.Contains(others, entry) {
			others = append(others, entry)
		}
	}
	why := "owner"
	if folder.own {
		why = "same-number"
	}
	if folder.pad.Number != "" {
		for _, known := range t.known[folder.pad.Number] {
			add(known.ID, why)
		}
		for _, live := range t.live { // a session that has just started has no transcript yet
			if session.ScratchpadNumber(live) == folder.pad.Number {
				add(live, why)
			}
		}
	} else {
		add(folder.pad.ID, why)
	}
	for _, live := range t.live {
		for _, named := range t.named[live] {
			if t.existing(named.Folder) == folder.Path {
				add(live, "works-here")
			}
		}
	}
	return others
}

// existing is the folder with symbolic links resolved, empty when there is none.
func (t *tracer) existing(folder string) string {
	path, err := filepath.EvalSymlinks(folder)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			t.failed(fmt.Errorf("temporary folder: %w", err))
		}
		return ""
	}
	return path
}
