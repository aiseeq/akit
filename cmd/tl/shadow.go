package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/aiseeq/akit/session"
	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcriptdb"
)

// Shadow repeats selected answers through the other backend. Repeats run detached and write one JSON line to the
// shadow journal. Database-to-files repeats are capped at the database line counts captured for the answer;
// database fallbacks are journaled separately.

const (
	shadowChildEnv     = "TL_SHADOW_CHILD"
	defaultShadowRate  = 0.1
	shadowPerForm      = 2 // repeats of one form at once
	shadowAll          = 4 // repeats at once in all
	shadowSampleKeys   = 10
	shadowJournalName  = "tl-shadow.jsonl"
	shadowSlotsDirName = "tl-shadow"
	shadowLogName      = "errors.log"
)

var shadowRepeatWarnAfter = 30 * time.Minute
var shadowRandomFloat = rand.Float64
var shadowCommand = exec.CommandContext
var shadowRunFiles = runOutput

// answer is what one call found, for the shadow: the result of a listing or --usage, the events of tl REF.
type answer struct {
	res    *result
	refs   []hit
	filled bool
	limits map[string]int
	// sessions are the session ids the session arguments named when the answer was given: each argument as given
	// (a REF by its id, the current session by "") to its sessionInput.
	sessions map[string]string
	// unpinned is why some session arguments have no id in sessions: the repeat looks them up anew.
	unpinned []string
	// paths are the transcripts the session arguments named.
	paths []string
}

// pin keeps the session id arg named for the answer, which found path for it: the repeat looks up the same id.
func (a *answer) pin(arg, home, path string) {
	if a == nil {
		return
	}
	a.paths = append(a.paths, path)
	id, err := sessionInput(arg, home, path)
	if err != nil {
		a.unpinned = append(a.unpinned, hideSafe(err.Error()))
		return
	}
	if id == "" {
		return
	}
	if a.sessions == nil {
		a.sessions = map[string]string{}
	}
	a.sessions[arg] = id
}

// pinCurrent keeps the id of the current session, as the environment of the answer gives it.
func (a *answer) pinCurrent(id, path string) {
	if a == nil {
		return
	}
	a.paths = append(a.paths, path)
	if a.sessions == nil {
		a.sessions = map[string]string{}
	}
	a.sessions[""] = id
}

// sessionInput is what a session argument named for the answer, which found path for it, apart from how a backend
// looks it up: the session id of a live session by that name, a full id itself, for an id prefix the id of path
// when it starts with the prefix. A path names its transcript by itself: "". Each backend of a repeat finds the
// transcript of the id on its own, so a backend that takes another transcript for it still differs. It lists no
// transcripts: the answer waits for it. An error — the argument is not pinned and the repeat looks it up anew.
func sessionInput(arg, home, path string) (string, error) {
	name := transcript.RefName(arg, home)
	if strings.HasSuffix(name, ".jsonl") || strings.Contains(name, "/") {
		return "", nil
	}
	alive, err := session.ForHome(home).Alive()
	if in, ok := alive[name]; ok {
		return in.SessionID, nil
	}
	if err != nil {
		return "", fmt.Errorf("%s: live sessions read with error: %w", arg, err)
	}
	if transcript.FindSessionID(name) == name {
		return name, nil
	}
	if id := sourceFullID(source{Path: path, ID: path}); strings.HasPrefix(id, name) {
		return id, nil
	}
	return "", fmt.Errorf("%s: the answer read %s, whose id does not start with it", arg, tilde(path, home))
}

// pinSessions points the session arguments of a repeat at the session ids they named for the answer: a live
// session name, an id prefix or the current session may name another session by the time the repeat runs.
func pinSessions(opts options, sessions map[string]string) options {
	if len(sessions) == 0 || opts.all {
		return opts
	}
	if len(opts.args) == 0 {
		if id, ok := sessions[""]; ok {
			opts.args = []string{id}
		}
		return opts
	}
	args := make([]string, len(opts.args))
	for i, arg := range opts.args {
		args[i] = arg
		if ref, line, ok, err := transcript.ParseEventRef(arg); ok && err == nil {
			if id, found := sessions[ref]; found {
				args[i] = id + ":" + strconv.Itoa(line)
			}
		} else if id, found := sessions[arg]; found {
			args[i] = id
		}
	}
	opts.args = args
	return opts
}

// shadowRate is TL_SHADOW_RATE: a share from 0 to 1.
func shadowRate() (float64, error) {
	raw, ok := os.LookupEnv("TL_SHADOW_RATE")
	if !ok || raw == "" {
		return defaultShadowRate, nil
	}
	rate, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, fmt.Errorf("TL_SHADOW_RATE=%q: %w", raw, err)
	}
	if rate < 0 || rate > 1 {
		return 0, fmt.Errorf("TL_SHADOW_RATE=%q: want a share from 0 to 1", raw)
	}
	return rate, nil
}

func stateDir(home string) string {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "akit")
	}
	return filepath.Join(home, ".local", "state", "akit")
}

func shadowJournal(home string) string {
	if path := os.Getenv("TL_SHADOW_JOURNAL"); path != "" {
		return path
	}
	return filepath.Join(stateDir(home), shadowJournalName)
}

// shadowSpec is what the repeat gets from the call: its arguments and moment, and what the file path found.
type shadowSpec struct {
	Args        []string       `json:"args"`
	Now         time.Time      `json:"now"`
	Cutoff      time.Time      `json:"cutoff"`
	Keys        []string       `json:"keys"`
	PrimaryS    float64        `json:"primary_s"`
	PrimaryCode int            `json:"primary_code"`
	Primary     string         `json:"primary"`
	Limits      map[string]int `json:"limits,omitempty"`
	Fallback    string         `json:"fallback,omitempty"`
	// Sessions are the session ids the session arguments named for the answer; the repeat looks up the same ids.
	Sessions map[string]string `json:"sessions,omitempty"`
	// Unpinned is why some session arguments have no id in Sessions.
	Unpinned string `json:"unpinned,omitempty"`
	// Paths are the transcripts the session arguments named for the answer.
	Paths   []string  `json:"paths,omitempty"`
	Started time.Time `json:"started"`
	// Dir is the caller's working directory: relative paths of the arguments and of the journal are its.
	Dir      string `json:"dir,omitempty"`
	Journal  string `json:"journal"`
	Slots    string `json:"slots"`
	ResultID string `json:"result_id,omitempty"`
}

// shadowRecord is one line of the journal.
type shadowRecord struct {
	Time      string   `json:"time"`
	Primary   string   `json:"primary"`
	Refused   []string `json:"refused,omitempty"`
	Tail      []string `json:"tail,omitempty"`
	Fallback  string   `json:"fallback,omitempty"`
	Expected  bool     `json:"expected,omitempty"`
	Lines     string   `json:"lines,omitempty"`    // why a wait call parsed the stored lines of all its transcripts
	Unpinned  string   `json:"unpinned,omitempty"` // why the repeat looked some session arguments up anew
	Args      []string `json:"args"`
	Until     string   `json:"until"`
	FilesKeys int      `json:"files_keys"`
	DBKeys    int      `json:"db_keys"`
	Diff      int      `json:"diff"`
	OnlyFiles []string `json:"only_files,omitempty"`
	OnlyDB    []string `json:"only_db,omitempty"`
	FilesS    float64  `json:"files_s"`
	DBS       float64  `json:"db_s"`
	FilesCode int      `json:"files_code"`
	DBCode    int      `json:"db_code"`
	Error     string   `json:"error,omitempty"`
}

// journalDBOnly records a call's distinct database-only refusal reasons independent of shadow sampling.
func journalDBOnly(args []string, e env, code int, stderr io.Writer) {
	if e.backend != backendDBOnly {
		return
	}
	if (e.refusals == nil || len(*e.refusals) == 0) && (e.tails == nil || len(*e.tails) == 0) {
		return
	}
	rec := shadowRecord{Time: time.Now().Format(time.RFC3339), Primary: backendDBOnly,
		Args: hideArgs(args), Diff: -1, DBCode: code}
	if e.refusals != nil {
		rec.Refused = make([]string, 0, len(*e.refusals))
		for _, reason := range *e.refusals {
			rec.Refused = append(rec.Refused, hideSafe(reason))
		}
	}
	if e.tails != nil {
		rec.Tail = make([]string, 0, len(*e.tails))
		for _, tail := range *e.tails {
			lines := make([]string, len(tail.lines))
			for i, line := range tail.lines {
				lines[i] = strconv.Itoa(line)
			}
			rec.Tail = append(rec.Tail, hideSafe(fmt.Sprintf("id=%s path=%s evLines=%d lines=%s", tail.id, tail.path, tail.evLines, strings.Join(lines, ","))))
		}
	}
	if err := appendJournal(shadowJournal(e.home), rec); err != nil {
		printMasked(stderr, fmt.Sprintf("tl: shadow journal: %v\n", err))
	}
}

// shadowCutoff is the moment both paths are compared up to.
func shadowCutoff(opts options, now time.Time) time.Time {
	if !opts.until.IsZero() && opts.until.Before(now) {
		return opts.until
	}
	return now
}

func boundShadowOptions(opts options, cutoff time.Time) options {
	if !cutoff.IsZero() && (opts.until.IsZero() || cutoff.Before(opts.until)) {
		opts.until = cutoff
	}
	return opts
}

// answerKeys are the events an answer found: path:line of each, a row per session for --usage.
func answerKeys(a *answer, opts options) []string {
	keys := []string{}
	if a.res == nil {
		for i := range a.refs {
			keys = append(keys, a.refs[i].src.Path+":"+strconv.Itoa(a.refs[i].ev.Line))
		}
		slices.Sort(keys)
		return keys
	}
	var hits []hit
	hits = append(hits, a.res.hits...)
	if opts.usage {
		return usageKeys(hits)
	}
	for i := range hits {
		keys = append(keys, hits[i].src.Path+":"+strconv.Itoa(hits[i].ev.Line))
	}
	slices.Sort(keys)
	return keys
}

func answerKeysWithin(a *answer, opts options, cutoff time.Time, limits map[string]int) []string {
	if a == nil {
		return nil
	}
	filtered := &answer{filled: a.filled}
	keep := func(h hit) bool {
		// REF output names the requested event directly and ignores --until. Keep its files keys
		// consistent with the database path, while still respecting the captured line limits.
		if a.res != nil && !cutoff.IsZero() && h.ev.Time.After(cutoff) {
			return false
		}
		if limits == nil {
			return true
		}
		limit, ok := limits[h.src.Path]
		return ok && h.ev.Line <= limit
	}
	for i := range a.refs {
		if keep(a.refs[i]) {
			filtered.refs = append(filtered.refs, a.refs[i])
		}
	}
	if a.res != nil {
		res := &result{}
		for i := range a.res.hits {
			if keep(a.res.hits[i]) {
				res.hits = append(res.hits, a.res.hits[i])
			}
		}
		filtered.res = res
	}
	return answerKeys(filtered, opts)
}

// usageKeys — a row per session: replies, the four token counts and the API price, as --usage counts them.
func usageKeys(hits []hit) []string {
	per := map[string]*tally{}
	for _, rp := range usageReplies(hits) {
		t := per[rp.session]
		if t == nil {
			t = &tally{}
			per[rp.session] = t
		}
		t.add(rp.r.Model, rp.r.Usage)
	}
	keys := make([]string, 0, len(per))
	for path, t := range per {
		keys = append(keys, fmt.Sprintf("%s\t%d\t%d\t%d\t%d\t%d\t%.2f", path, t.replies, t.input, t.cacheWrite, t.cacheRead, t.outp, t.usd))
	}
	slices.Sort(keys)
	return keys
}

// keyDiff counts the keys in one list only, each key as often as it is there more than in the other; samples
// are the first of them.
func keyDiff(a, b []string) (n int, onlyA, onlyB []string) {
	i, j := 0, 0
	add := func(list *[]string, key string) {
		n++
		if len(*list) < shadowSampleKeys {
			*list = append(*list, shortKey(key))
		}
	}
	for i < len(a) || j < len(b) {
		switch {
		case j == len(b) || i < len(a) && a[i] < b[j]:
			add(&onlyA, a[i])
			i++
		case i == len(a) || b[j] < a[i]:
			add(&onlyB, b[j])
			j++
		default:
			i++
			j++
		}
	}
	return n, onlyA, onlyB
}

// shortKey names the transcript of a key by its id, not its path.
func shortKey(key string) string {
	path, rest, ok := strings.Cut(key, "\t")
	sep := "\t"
	if !ok {
		i := strings.LastIndexByte(key, ':')
		if i < 0 {
			return key
		}
		path, rest, sep = key[:i], key[i+1:], ":"
	}
	id := sourceFullID(source{Path: path, ID: path})
	return id[:min(8, len(id))] + sep + rest
}

// formSlot names the form of a call: the repeats of one form at once are limited apart from all of them.
func formSlot(args []string) string {
	sum := sha256.Sum256([]byte(strings.Join(args, "\x00")))
	return hex.EncodeToString(sum[:6])
}

func shadowForm(args []string) string {
	flags := make([]string, 0, len(args))
	positionals := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			positionals++
			continue
		}
		name := a
		if j := strings.IndexByte(name, '='); j >= 0 {
			name = name[:j]
		}
		flags = append(flags, name)
		if !strings.Contains(a, "=") && slices.Contains(shadowValueFlags, name) && i+1 < len(args) {
			i++
		}
	}
	return strings.Join(flags, "\x00") + fmt.Sprintf("\x00%d", positionals)
}

// shadowStarts counts the repeats this process started.
var shadowStarts atomic.Int64
var shadowSpawner = spawnShadow

// startShadow starts a detached repeat of the call; the call does not wait for
// it. Nothing starts when shadowPerForm repeats of this form or shadowAll in all already run. The repeat has no
// terminal: what it cannot write to the journal goes to shadowLogName beside the slots.
func startShadow(spec shadowSpec, form string) error {
	if err := os.MkdirAll(spec.Slots, 0o700); err != nil {
		return fmt.Errorf("shadow slots: %w", err)
	}
	if spec.Started.IsZero() {
		spec.Started = time.Now()
	}
	if spec.Dir == "" {
		if dir, err := os.Getwd(); err == nil {
			spec.Dir = dir
		}
	}
	for _, slot := range []struct {
		prefix string
		n      int
	}{{"form-" + form, shadowPerForm}, {"all", shadowAll}} {
		free, err := slotFree(spec.Slots, slot.prefix, slot.n)
		if err != nil || !free {
			return err
		}
	}
	specPath, err := writeSpec(spec)
	if err != nil {
		return err
	}
	if err := shadowSpawner(specPath, filepath.Join(spec.Slots, shadowLogName), spec.Primary); err != nil {
		return errors.Join(err, removeSpec(specPath))
	}
	shadowStarts.Add(1)
	return nil
}

func writeSpec(spec shadowSpec) (string, error) {
	f, err := os.CreateTemp(spec.Slots, "spec-*.json")
	if err != nil {
		return "", fmt.Errorf("shadow spec: %w", err)
	}
	spec.ResultID = filepath.Base(f.Name())
	data, err := json.Marshal(spec)
	if err != nil {
		return "", errors.Join(fmt.Errorf("shadow spec: %w", err), f.Close(), removeSpec(f.Name()))
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Close()); err != nil {
		return "", errors.Join(fmt.Errorf("shadow spec: %w", err), removeSpec(f.Name()))
	}
	return f.Name(), nil
}

func removeSpec(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove shadow spec: %w", err)
	}
	return nil
}

func spawnShadow(specPath, logPath, primary string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find tl executable: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("shadow log: %w", err)
	}
	cmd := exec.Command(exe)
	cmd.Env = shadowEnv(map[string]string{"TL_SHADOW_LAUNCH": specPath, "TL_SHADOW_LOG": logPath, "TL_SHADOW_PRIMARY": primary})
	cmd.Stderr = logFile
	cmd.SysProcAttr = detached()
	err = cmd.Start()
	closeErr := logFile.Close()
	if err != nil {
		return errors.Join(fmt.Errorf("start shadow: %w", err), closeErr)
	}
	if err := cmd.Process.Release(); err != nil {
		return fmt.Errorf("start shadow: %w", err)
	}
	return closeErr
}

// shadowHeavyEvery is how often a heavy files repeat of one form may run: such a repeat waits for the machine queue
// and holds it for minutes.
const shadowHeavyEvery = time.Hour

// shadowStopDelay is how long a stopped repeat may take to end before it is killed.
var shadowStopDelay = 10 * time.Second

// shadowLightLimit is how long a light repeat may wait for its slot, and then how long it may run: a stuck one would
// hold the slot, and the light repeats after it would not start.
var shadowLightLimit = 10 * time.Minute

// shadowLightLockName is the slot of light repeats: they run past the machine queue, one at a time, and the others
// wait for it.
const shadowLightLockName = "light.lock"

// shadowHeavyLooseFlags do not make a heavy form of their own: the window goes with its value, a pattern keeps only its
// name.
var (
	shadowWindowFlags  = []string{"--since", "--until"}
	shadowPatternFlags = []string{"--grep", "--raw", "--wait"}
)

// shadowReadSize is the read of the files repeat of spec, weighed by readSize as admission weighs a call. An error
// names why the sources could not be named; the repeat then fails at the same step without reading.
var shadowReadSize = func(spec shadowSpec, home string) (int64, error) {
	opts, err := parseArgs(spec.Args, spec.Now)
	if err != nil {
		return 0, err
	}
	opts = pinSessions(boundShadowOptions(opts, spec.Cutoff), spec.Sessions)
	refs, err := splitRefs(opts.args)
	if err != nil {
		return 0, err
	}
	var sources []source
	if len(refs) > 0 {
		roots := transcript.EventRootsForHome(home)
		for _, ref := range refs {
			src, _, err := transcript.ResolveEventRef(fmt.Sprintf("%s:%d", ref.id, ref.line), roots)
			if err != nil {
				return 0, err
			}
			sources = append(sources, src)
		}
		return readSize(sources, nil, nil, false), nil
	}
	e := env{home: home, sessionID: os.Getenv("CLAUDE_CODE_SESSION_ID"), now: spec.Now}
	if sources, err = resolve(opts, e); err != nil {
		return 0, err
	}
	f, err := newFilter(opts)
	if err != nil {
		return 0, err
	}
	return readSize(sources, nil, replyCacheFor(opts, spec.Now), len(f.needles) > 0), nil
}

// shadowHeavyForm is the kind of call a heavy repeat is limited by: the set of its flags in any order, without the
// window (--since and --until with their values) and without the values of patterns (--grep and the like), and the
// number of its references. Calls that differ in the window or the pattern only are one heavy form.
func shadowHeavyForm(args []string) string {
	kept := make([]string, 0, len(args))
	positionals := 0
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			positionals++
			continue
		}
		name, value, inline := strings.Cut(args[i], "=")
		takesValue := slices.Contains(shadowValueFlags, name)
		if takesValue && !inline && i+1 < len(args) {
			i++
			value = args[i]
		}
		switch {
		case slices.Contains(shadowWindowFlags, name):
			continue
		case takesValue && !slices.Contains(shadowPatternFlags, name):
			name += "=" + value
		}
		kept = append(kept, name)
	}
	slices.Sort(kept)
	return strings.Join(slices.Compact(kept), "\x00") + fmt.Sprintf("\x00%d", positionals)
}

// claimHeavyShadow tells whether a heavy repeat of the form of args may run now, and marks it run when it may: the
// mark is a file in dir with the time, replaced whole. Marks older than shadowHeavyEvery are removed. The time is read
// from clock under the lock: a claim that waited for it sees the mark of the one before as past.
func claimHeavyShadow(dir string, args []string, clock func() time.Time) (bool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("heavy shadow mark: %w", err)
	}
	release, lockFile, acquired, err := lockShadowResultTimeout(filepath.Join(dir, "heavy.lock"), time.Second)
	if err != nil {
		return false, fmt.Errorf("heavy shadow mark: %w", err)
	}
	if !acquired {
		return false, nil
	}
	defer lockFile.Close()
	defer release()
	now := clock()
	mark := shadowHeavyMark(dir, args)
	if data, err := os.ReadFile(mark); err == nil {
		if last, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data))); err == nil && now.Sub(last) < shadowHeavyEvery && !last.After(now) {
			return false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("heavy shadow mark: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".heavy-*")
	if err != nil {
		return false, fmt.Errorf("heavy shadow mark: %w", err)
	}
	_, werr := tmp.WriteString(now.Format(time.RFC3339Nano))
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return false, errors.Join(fmt.Errorf("heavy shadow mark: %w", err), os.Remove(tmp.Name()))
	}
	if err := os.Rename(tmp.Name(), mark); err != nil {
		return false, errors.Join(fmt.Errorf("heavy shadow mark: %w", err), os.Remove(tmp.Name()))
	}
	if err := pruneHeavyMarks(dir, mark, now); err != nil {
		fmt.Fprintf(os.Stderr, "%s tl: shadow: %v\n", now.Format(time.RFC3339), err)
	}
	return true, nil
}

// shadowHeavyMark is the file in dir that holds when a heavy repeat of the form of args last ran.
func shadowHeavyMark(dir string, args []string) string {
	sum := sha256.Sum256([]byte(shadowHeavyForm(args)))
	return filepath.Join(dir, "heavy-"+hex.EncodeToString(sum[:6]))
}

// pruneHeavyMarks removes the marks of other forms that no longer hold a repeat back.
func pruneHeavyMarks(dir, keep string, now time.Time) error {
	marks, err := filepath.Glob(filepath.Join(dir, "heavy-*"))
	if err != nil {
		return fmt.Errorf("prune heavy shadow marks: %w", err)
	}
	var errs []error
	for _, mark := range marks {
		if info, err := os.Stat(mark); mark != keep && err == nil && now.Sub(info.ModTime()) >= shadowHeavyEvery {
			if err := os.Remove(mark); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("prune heavy shadow mark: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// runShadowLauncher runs the repeat of the spec at specPath and removes the spec: the repeat takes it off as it starts,
// and a repeat that never started (refused or stopped in the queue, failed to start) leaves it behind. The spec is a
// spec-*.json beside logPath, in the slots the call wrote both to; a path elsewhere is left as it is and not run.
func runShadowLauncher(specPath, logPath, primary string) error {
	if !ownSpec(specPath, logPath) {
		return fmt.Errorf("shadow spec %s: not a spec-*.json of the shadow slots %s", specPath, filepath.Dir(logPath))
	}
	pruneErr := pruneShadowResults(filepath.Dir(logPath), time.Now())
	err := launchShadow(specPath, logPath, primary)
	return errors.Join(pruneErr, err, removeSpec(specPath))
}

// pruneShadowResults removes result markers older than a day: both sides of a repeat are over long before that.
func pruneShadowResults(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("old shadow results: %w", err)
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, "result-") || !strings.HasSuffix(name, ".lock") {
			continue
		}
		info, err := entry.Info()
		if err == nil && now.Sub(info.ModTime()) > 24*time.Hour {
			err = os.Remove(filepath.Join(dir, name))
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("old shadow result: %w", err))
		}
	}
	return errors.Join(errs...)
}

// ownSpec tells whether specPath is a spec the call wrote to the slots beside logPath.
func ownSpec(specPath, logPath string) bool {
	if specPath == "" || logPath == "" {
		return false
	}
	matched, err := filepath.Match("spec-*.json", filepath.Base(specPath))
	return err == nil && matched && filepath.Clean(filepath.Dir(specPath)) == filepath.Clean(filepath.Dir(logPath))
}

// shadowPlan is how the repeat runs: the program with its arguments, whether it is a light repeat, which takes the
// light slot first, and whether it waits in the machine queue; skip — the repeat does not run now.
type shadowPlan struct {
	program string
	args    []string
	light   bool
	queued  bool
	skip    bool
}

// shadowProgram is what runs the repeat of spec: tl itself, or tl through the machine queue of graft. The files repeat is weighed as a call is: a light one runs past the queue at the lowest
// CPU and disk priority, one at a time; a heavy one waits for the queue, and one heavy form at most once in
// shadowHeavyEvery.
func shadowProgram(spec shadowSpec, primary, exe string) (shadowPlan, error) {
	if primary != backendDB {
		return shadowPlan{program: exe}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return shadowPlan{}, fmt.Errorf("shadow: %w", err)
	}
	if !shadowHeavy(spec, home) {
		program, args := lowPriority(exe)
		return shadowPlan{program: program, args: args, light: true}, nil
	}
	due, err := claimHeavyShadow(spec.Slots, spec.Args, time.Now)
	if err != nil {
		return shadowPlan{}, err
	}
	if !due {
		fmt.Fprintf(os.Stderr, "%s tl: shadow: heavy repeat of form %s skipped: one ran within %s\n", time.Now().Format(time.RFC3339),
			strings.TrimPrefix(filepath.Base(shadowHeavyMark(spec.Slots, spec.Args)), "heavy-"), shadowHeavyEvery)
		return shadowPlan{skip: true}, nil
	}
	graft, err := exec.LookPath("graft")
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s tl: shadow: %v; heavy repeat without the queue\n", time.Now().Format(time.RFC3339), err)
		return shadowPlan{program: exe}, nil
	}
	// --local: the transcripts and the database tl reads are on this machine only.
	return shadowPlan{program: graft, args: []string{"exec", "--heavy", "--local", "--", exe}, queued: true}, nil
}

// shadowHeavy tells whether the files repeat of spec reads past heavyThreshold. A repeat that cannot be weighed is
// light: it fails where the weighing did, before reading.
func shadowHeavy(spec shadowSpec, home string) bool {
	size, err := shadowReadSize(spec, home)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s tl: shadow: weigh the repeat: %s; run without the queue\n", time.Now().Format(time.RFC3339), hideSafe(err.Error()))
		return false
	}
	return size >= heavyThreshold
}

func launchShadow(specPath, logPath, primary string) error {
	data, err := os.ReadFile(specPath)
	if err != nil {
		return fmt.Errorf("shadow spec: %w", err)
	}
	var spec shadowSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("shadow spec %s: %w", specPath, err)
	}
	if !holdShadowSlots(spec) {
		return nil
	}
	defer releaseHeldSlots()
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find tl executable: %w", err)
	}
	// A launcher stopped by a signal stops the repeat too, graft gently, and then removes the spec.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	plan, err := shadowProgram(spec, primary, exe)
	if err != nil || plan.skip {
		return err
	}
	runCtx := ctx
	if plan.light {
		release, err := waitLightSlot(ctx, spec.Slots, logPath)
		if err != nil || release == nil {
			return err
		}
		defer release()
		var cancelRun context.CancelFunc
		runCtx, cancelRun = context.WithTimeout(ctx, shadowLightLimit)
		defer cancelRun()
	}
	// Started is the primary read's start and may predate a long graft queue wait. This process begins after graft
	// admits the shadow, so the diagnostic work window starts only once graft reports admission.
	cmd := shadowCommand(runCtx, plan.program, plan.args...)
	if stop := shadowRepeatStop(cmd); stop != nil {
		cmd.Cancel = stop
	}
	cmd.WaitDelay = shadowStopDelay
	// graft names a queued run by the repository or folder it starts in: the repeat starts in its slots, without the
	// caller's GIT_DIR and GIT_WORK_TREE, so the queue knows it as a repeat of tl, not as a run of the job that made
	// the call. The repeat goes back to the caller's folder itself; it reads no repository.
	cmd.Dir = spec.Slots
	values := map[string]string{shadowChildEnv: specPath, "TL_SHADOW_SLOTS_HELD": "1", "TL_SHADOW_LAUNCH": "", "TL_SHADOW_LOG": "", "TL_SHADOW_PRIMARY": ""}
	if primary == backendDB {
		values["TL_BACKEND"] = backendFiles
	}
	cmd.Env = slices.DeleteFunc(shadowEnv(values), func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=")
	})
	cmd.Stdout = io.Discard
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("shadow log: %w", err)
	}
	admitted := make(chan struct{})
	var admitOnce sync.Once
	markAdmitted := func() { admitOnce.Do(func() { close(admitted) }) }
	filteredLog := &graftLogWriter{w: logFile, onAdmitted: markAdmitted}
	cmd.Stderr = filteredLog
	if !plan.queued {
		markAdmitted()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	err = awaitRepeat(done, admitted, logFile)
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		fmt.Fprintf(logFile, "%s tl: shadow: light repeat ran past %s; stopped\n", time.Now().Format(time.RFC3339), shadowLightLimit)
		err = nil
	}
	flushErr := filteredLog.Flush()
	closeErr := logFile.Close()
	return errors.Join(err, flushErr, closeErr)
}

// awaitRepeat waits for the repeat to end and warns in log once it has run shadowRepeatWarnAfter since admitted.
func awaitRepeat(done <-chan error, admitted <-chan struct{}, log io.Writer) error {
	var timer *time.Timer
	var timerC <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		select {
		case <-admitted:
			if timer == nil {
				timer = time.NewTimer(shadowRepeatWarnAfter)
				timerC = timer.C
			}
			admitted = nil
		case <-timerC:
			fmt.Fprintf(log, "tl: shadow repeat is still running after %s; waiting\n", shadowRepeatWarnAfter)
			timerC = nil
		case err := <-done:
			return err
		}
	}
}

// waitLightSlot holds the slot of light repeats in slots once it is free. A nil release — the slot stayed held for
// shadowLightLimit: the repeat is dropped and a line in logPath says so.
func waitLightSlot(ctx context.Context, slots, logPath string) (func(), error) {
	waitCtx, cancelWait := context.WithTimeout(ctx, shadowLightLimit)
	defer cancelWait()
	release, err := waitShadowSlot(waitCtx, filepath.Join(slots, shadowLightLockName))
	if err == nil {
		return release, nil
	}
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return nil, fmt.Errorf("shadow: wait for the light slot: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("shadow log: %w", err)
	}
	_, werr := fmt.Fprintf(logFile, "%s tl: shadow: light slot not free within %s; repeat dropped\n", time.Now().Format(time.RFC3339), shadowLightLimit)
	if err := errors.Join(werr, logFile.Close()); err != nil {
		return nil, fmt.Errorf("shadow log: %w", err)
	}
	return nil, nil
}

type graftLogWriter struct {
	w          io.Writer
	buf        []byte
	onAdmitted func()
}

func (w *graftLogWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := strings.IndexByte(string(w.buf), '\n')
		if i < 0 {
			break
		}
		line := string(w.buf[:i+1])
		w.buf = w.buf[i+1:]
		if (graftAdmittedLine(line) || !strings.HasPrefix(line, "graft:")) && w.onAdmitted != nil {
			w.onAdmitted()
		}
		if !graftServiceLine(line) {
			if _, err := io.WriteString(w.w, line); err != nil {
				return len(p), err
			}
		}
	}
	return len(p), nil
}

func (w *graftLogWriter) Flush() error {
	if len(w.buf) == 0 || graftServiceLine(string(w.buf)) {
		w.buf = nil
		return nil
	}
	if w.onAdmitted != nil && !strings.HasPrefix(string(w.buf), "graft:") {
		w.onAdmitted()
	}
	_, err := w.w.Write(w.buf)
	w.buf = nil
	return err
}

func graftServiceLine(line string) bool {
	return strings.HasPrefix(line, "graft: exec: heavy, on this machine:") ||
		strings.HasPrefix(line, "graft: waiting") ||
		strings.HasPrefix(line, "graft: exec: waiting") || strings.HasPrefix(line, "graft: exec: ") && strings.Contains(line, ", waiting") ||
		strings.HasPrefix(line, "graft: exec: heavy, admitted after ") ||
		strings.Contains(line, "moved from ") && strings.HasPrefix(line, "graft: exec: ") ||
		strings.HasPrefix(line, "graft: exec: runnable ")
}

func graftAdmittedLine(line string) bool {
	return strings.HasPrefix(line, "graft: exec: heavy, admitted after ")
}

func holdShadowSlots(spec shadowSpec) bool {
	formHeld, err := holdSlot(spec.Slots, "form-"+formSlot(spec.Args), shadowPerForm)
	if err != nil || !formHeld {
		return false
	}
	allHeld, err := holdSlot(spec.Slots, "all", shadowAll)
	if err != nil || !allHeld {
		releaseHeldSlots()
		return false
	}
	return true
}

func releaseHeldSlots() {
	heldMu.Lock()
	defer heldMu.Unlock()
	for _, release := range heldSlots {
		release()
	}
	heldSlots = nil
}

func shadowEnv(values map[string]string) []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		keep := true
		for key := range values {
			if strings.HasPrefix(entry, key+"=") {
				keep = false
				break
			}
		}
		if keep {
			env = append(env, entry)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		env = append(env, key+"="+values[key])
	}
	return env
}

// slotFree tells whether one of the n slots named prefix is not held now.
func slotFree(dir, prefix string, n int) (bool, error) {
	for i := range n {
		release, err := takeSlot(filepath.Join(dir, fmt.Sprintf("%s-%d.lock", prefix, i)))
		if err != nil {
			return false, err
		}
		if release != nil {
			release()
			return true, nil
		}
	}
	return false, nil
}

// heldSlots keep the slots holdSlot took reachable: a dropped release lets the collector close the file, and
// the lock goes with it.
var (
	heldMu    sync.Mutex
	heldSlots []func()
)

// holdSlot takes one of the n slots named prefix for the life of the process; false — all are held.
func holdSlot(dir, prefix string, n int) (bool, error) {
	for i := range n {
		release, err := takeSlot(filepath.Join(dir, fmt.Sprintf("%s-%d.lock", prefix, i)))
		if err != nil {
			return false, err
		}
		if release != nil {
			heldMu.Lock()
			heldSlots = append(heldSlots, release)
			heldMu.Unlock()
			return true, nil
		}
	}
	return false, nil
}

// shadowAfter journals database fallbacks, waits read without their records, and starts a repeat for a selected primary answer.
func shadowAfter(a *answer, opts options, e env, code int, elapsed time.Duration, stderr io.Writer) {
	if journalFallback(opts, e, code, elapsed, stderr) {
		return
	}
	if a == nil {
		return
	}
	if !a.filled || code != 0 && code != exitNone {
		return
	}
	if e.backend == backendDB {
		if !e.shadowPicked || a.limits == nil {
			return
		}
		cutoff := shadowCutoff(opts, e.now)
		spec := shadowSpec{Args: opts.originalArgs, Now: e.now, Cutoff: cutoff, Keys: answerKeysWithin(a, opts, cutoff, a.limits),
			PrimaryS: elapsed.Seconds(), PrimaryCode: code, Primary: backendDB, Limits: a.limits, Sessions: a.sessions,
			Unpinned: strings.Join(a.unpinned, "; "), Paths: a.paths,
			Journal: shadowJournal(e.home), Slots: filepath.Join(stateDir(e.home), shadowSlotsDirName)}
		if err := startShadow(spec, formSlot(opts.originalArgs)); err != nil {
			printMasked(stderr, fmt.Sprintf("tl: shadow: %v\n", err))
		}
		return
	}
	_, err := transcriptdb.CheckHealth(e.home)
	if err != nil {
		if e.dbTrace != nil {
			fmt.Fprintf(e.dbTrace, "tl: shadow freshness state: %v; no shadow\n", err)
		}
		return
	}
	if e.backend != backendFiles || !e.shadowPicked {
		return
	}
	cutoff := shadowCutoff(opts, e.now)
	spec := shadowSpec{Args: opts.originalArgs, Now: e.now, Cutoff: cutoff, Keys: answerKeysWithin(a, opts, cutoff, nil), PrimaryS: elapsed.Seconds(),
		PrimaryCode: code, Primary: backendFiles, Sessions: a.sessions, Unpinned: strings.Join(a.unpinned, "; "),
		Journal: shadowJournal(e.home), Slots: filepath.Join(stateDir(e.home), shadowSlotsDirName)}
	if err := startShadow(spec, formSlot(opts.originalArgs)); err != nil {
		printMasked(stderr, fmt.Sprintf("tl: shadow: %v\n", err))
	}
}

func journalFallback(opts options, e env, code int, elapsed time.Duration, stderr io.Writer) bool {
	if e.fallback == nil || e.fallback.reason == "" && e.fallback.lines == "" {
		return false
	}
	rec := shadowRecord{Time: time.Now().Format(time.RFC3339), Args: hideArgs(opts.originalArgs), Primary: backendDB, Lines: e.fallback.lines, Diff: -1}
	if e.fallback.reason == "" {
		rec.DBS, rec.DBCode = round3(elapsed.Seconds()), code
	} else {
		filesS := elapsed.Seconds()
		if e.fallback.filesS > 0 {
			filesS = e.fallback.filesS
		}
		rec.Fallback, rec.Expected = e.fallback.reason, strings.Contains(e.fallback.reason, "requested data may predate retained events")
		rec.FilesS, rec.FilesCode = round3(filesS), code
	}
	if err := appendJournal(shadowJournal(e.home), rec); err != nil {
		printMasked(stderr, fmt.Sprintf("tl: shadow journal: %v\n", err))
	}
	return true
}

func hideArgs(args []string) []string {
	masked := make([]string, len(args))
	for i, arg := range args {
		masked[i] = hideSafe(arg)
	}
	return masked
}

// runShadowChild repeats the call, compares the answers and writes the journal.
func runShadowChild(specPath string) error {
	data, err := os.ReadFile(specPath)
	if err != nil {
		return fmt.Errorf("shadow spec: %w", err)
	}
	if err := removeSpec(specPath); err != nil {
		return err
	}
	var spec shadowSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("shadow spec %s: %w", specPath, err)
	}
	if spec.Dir != "" {
		// A folder gone by now leaves only relative paths unread; the repeat still runs and records them.
		if err := os.Chdir(spec.Dir); err != nil {
			fmt.Fprintf(os.Stderr, "%s tl: shadow: the caller's folder: %v\n", time.Now().Format(time.RFC3339), err)
		}
	}
	slotsHeld, err := parseBoolEnv("TL_SHADOW_SLOTS_HELD")
	if err != nil {
		return fmt.Errorf("TL_SHADOW_SLOTS_HELD: %w", err)
	}
	if !slotsHeld {
		if !holdShadowSlots(spec) {
			return nil
		}
		defer releaseHeldSlots()
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("shadow: %w", err)
	}
	if err := useMaskKey(maskKeyPath(home)); err != nil {
		// the plain mask stays: the journal holds arguments, not event texts
		fmt.Fprintf(os.Stderr, "tl: shadow: %v\n", err)
	}
	return appendShadowRecord(spec, shadowRepeat(spec, home))
}

func shadowRepeat(spec shadowSpec, home string) shadowRecord {
	args := make([]string, len(spec.Args))
	for i, a := range spec.Args {
		args[i] = hideSafe(a)
	}
	primary := spec.Primary
	if primary == "" {
		primary = backendFiles
	}
	rec := shadowRecord{Time: time.Now().Format(time.RFC3339), Args: args, Primary: primary, Fallback: spec.Fallback, Unpinned: spec.Unpinned, Diff: -1}
	if primary == backendFiles {
		rec.FilesKeys, rec.FilesS, rec.FilesCode = len(spec.Keys), round3(spec.PrimaryS), spec.PrimaryCode
	} else {
		rec.DBKeys, rec.DBS, rec.DBCode = len(spec.Keys), round3(spec.PrimaryS), spec.PrimaryCode
	}
	if !spec.Cutoff.IsZero() {
		rec.Until = spec.Cutoff.Format(time.RFC3339Nano)
	}
	opts, err := parseArgs(spec.Args, spec.Now)
	if err != nil {
		rec.Error = err.Error()
		return rec
	}
	opts = pinSessions(boundShadowOptions(opts, spec.Cutoff), spec.Sessions)
	refs, err := splitRefs(opts.args)
	if err != nil {
		rec.Error = err.Error()
		return rec
	}
	a := &answer{}
	e := env{home: home, configHome: os.Getenv("XDG_CONFIG_HOME"), sessionID: os.Getenv("CLAUDE_CODE_SESSION_ID"), now: spec.Now, collect: a}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	var code int
	var c *chClient
	if primary == backendFiles {
		var clientErr error
		c, clientErr = newCHClientFromEnv()
		if clientErr != nil {
			rec.Error = hideSafe(clientErr.Error())
			return rec
		}
		code, err = runDB(ctx, c, opts, e, refs, io.Discard, io.Discard)
		rec.DBS, rec.DBCode = round3(time.Since(start).Seconds()), code
	} else {
		e.backend = backendFiles
		fileAnswer := &answer{}
		e.collect = fileAnswer
		done := make(chan int, 1)
		go func() { done <- shadowRunFiles(opts, e, io.Discard, io.Discard) }()
		select {
		case code = <-done:
		case <-ctx.Done():
			rec.Error = fmt.Sprintf("files repeat stopped: %v", ctx.Err())
			return rec
		}
		keys := answerKeysWithin(fileAnswer, opts, spec.Cutoff, spec.Limits)
		rec.FilesS, rec.FilesCode, rec.FilesKeys = round3(time.Since(start).Seconds()), code, len(keys)
		dbKeys := keysOnDisk(spec.Keys)
		rec.Diff, rec.OnlyFiles, rec.OnlyDB = keyDiff(keysOnDisk(keys), dbKeys)
		want := spec.PrimaryCode
		if slices.ContainsFunc(spec.Paths, goneFromDisk) {
			want = exitUsage
		} else if len(dbKeys) < len(spec.Keys) {
			want = exitNone
		}
		if code != spec.PrimaryCode && code != want {
			rec.Error = fmt.Sprintf("exit %d through files, %d through database", code, spec.PrimaryCode)
		}
		return rec
	}
	if err != nil {
		rec.Error = hideSafe(err.Error())
		fmt.Fprintf(os.Stderr, "tl: shadow repeat: %s\n", rec.Error)
		return rec
	}
	keys := answerKeysWithin(a, opts, spec.Cutoff, a.limits)
	spec.Keys = filterShadowLines(spec.Keys, a.limits)
	rec.DBKeys = len(keys)
	dbKeys := keysOnDisk(keys)
	rec.Diff, rec.OnlyFiles, rec.OnlyDB = keyDiff(keysOnDisk(spec.Keys), dbKeys)
	if code != spec.PrimaryCode && len(dbKeys) == len(keys) {
		rec.Error = fmt.Sprintf("exit %d through the database, %d through files", code, spec.PrimaryCode)
	}
	return rec
}

// keysOnDisk returns the path:line keys of the transcripts whose files are there: the database alone has the events
// of a removed one, so they are no difference, nor is the exit code a backend gives for want of them.
func keysOnDisk(keys []string) []string {
	gone := map[string]bool{}
	var kept []string
	for _, key := range keys {
		path := key[:strings.LastIndexByte(key, ':')]
		if _, known := gone[path]; !known {
			gone[path] = goneFromDisk(path)
		}
		if !gone[path] {
			kept = append(kept, key)
		}
	}
	return kept
}

// goneFromDisk: there is no such file. A file that cannot be examined counts as there.
func goneFromDisk(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

func filterShadowLines(keys []string, limits map[string]int) []string {
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		path, raw, ok := strings.Cut(key, ":")
		if !ok {
			if strings.Contains(key, "\t") {
				out = append(out, key)
			}
			continue
		}
		line, err := strconv.Atoi(raw)
		if err == nil && line <= limits[path] {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// hideSafe masks what goes to the journal from the call: a pasted key may be in an argument.
func hideSafe(s string) string {
	masked, _ := hide(s)
	return masked
}

func round3(x float64) float64 { return float64(int64(x*1000+0.5)) / 1000 }

// appendJournal adds one line to the journal: the writes of concurrent repeats are whole lines.
func appendJournal(path string, rec shadowRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("shadow record: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("shadow journal: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("shadow journal: %w", err)
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("shadow journal: %w", err)
	}
	return errors.Join(f.Close())
}

// appendShadowRecord lets a launcher and its detached repeat race to report one timeout only once.
func appendShadowRecord(spec shadowSpec, rec shadowRecord) error {
	if spec.ResultID == "" {
		return appendJournal(spec.Journal, rec)
	}
	if err := os.MkdirAll(spec.Slots, 0o700); err != nil {
		return fmt.Errorf("shadow result: %w", err)
	}
	marker := filepath.Join(spec.Slots, "result-"+spec.ResultID+".lock")
	release, f, err := lockShadowResult(marker)
	if err != nil {
		return fmt.Errorf("shadow result lock: %w", err)
	}
	defer f.Close()
	defer release()
	state, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("read shadow result lock: %w", err)
	}
	if string(state) == "done" {
		return nil
	}
	if err := appendJournal(spec.Journal, rec); err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return fmt.Errorf("mark shadow result: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("mark shadow result: %w", err)
	}
	if _, err := io.WriteString(f, "done"); err != nil {
		return fmt.Errorf("mark shadow result: %w", err)
	}
	return f.Sync()
}

// pickShadow decides whether this call is repeated through the other backend.
func pickShadow(opts options, backend string) (bool, error) {
	// These forms aggregate multiple events before producing stdout. A line
	// cutoff cannot undo a later answer or activity already folded into a row.
	if opts.worktime || opts.openQuestions {
		return false, nil
	}
	// --usage aggregates events into session rows, so its keys have no event line to cap.
	// Context output is derived from neighbouring events; shadow's per-row line/time cap can drop the
	// matching event while retaining its neighbour and report a false backend difference.
	// --wait and --wait-all give durations, not events: there are no keys to compare.
	if !dbForm(opts) || waitForm(opts) || opts.usage || opts.context > 0 || backend != backendFiles && backend != backendDB {
		return false, nil
	}
	rate, err := shadowRate()
	if err != nil {
		return false, err
	}
	if rate == 0 {
		return false, nil
	}
	if backend == backendDB {
		form := shadowForm(opts.originalArgs)
		if unseen, err := rememberShadowForm(form); err != nil {
			return false, err
		} else if unseen {
			return true, nil
		}
	}
	return shadowRandomFloat() < rate, nil
}

func rememberShadowForm(form string) (_ bool, retErr error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, fmt.Errorf("find home for shadow forms: %w", err)
	}
	dir := filepath.Join(stateDir(home), shadowSlotsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create shadow slots directory: %w", err)
	}
	path := filepath.Join(dir, "seen-forms")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return false, fmt.Errorf("open seen shadow forms: %w", err)
	}
	release, lockFile, acquired, err := lockShadowResultTimeout(path+".lock", time.Second)
	if err != nil {
		_ = file.Close()
		return false, fmt.Errorf("lock seen shadow forms: %w", err)
	}
	if !acquired {
		_ = file.Close()
		return false, nil
	}
	defer lockFile.Close()
	defer release()
	defer func() {
		if err := file.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close seen shadow forms: %w", err))
		}
	}()
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return false, fmt.Errorf("seek seen shadow forms: %w", err)
	}
	b, err := io.ReadAll(file)
	if err != nil {
		return false, fmt.Errorf("read seen shadow forms: %w", err)
	}
	if slices.Contains(strings.Split(string(b), "\n"), form) {
		return false, nil
	}
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		return false, fmt.Errorf("seek end of seen shadow forms: %w", err)
	}
	if _, err := fmt.Fprintln(file, form); err != nil {
		return false, fmt.Errorf("append seen shadow form: %w", err)
	}
	return true, nil
}
