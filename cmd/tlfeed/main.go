// tlfeed — loads transcripts into ClickHouse as they are written: every complete line of every file tl --all
// --codex --codex-ext reads goes to raw as it is (a file is rebuilt from it byte for byte; --cut-images changes old ones), its events as tl parses them to
// events, and how far each file is loaded to files. It runs until stopped: every --tick (5s) it loads the new complete
// lines; a line still being written waits. A server that is down is waited for. --once loads what there is and
// exits; --verify and --check compare the tables with the files.
//
// Exit codes: 0 — done or stopped; 1 — a check found a difference or a one-off command failed; 2 — a usage or
// setup error.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/filelock"
	"github.com/aiseeq/akit/v2/internal/cliout"
)

const usage = `tlfeed — load transcripts into ClickHouse as they are written.

Usage:
  tlfeed [flags]                 follow: every --tick load the new complete lines (until SIGTERM)
  tlfeed --once [flags]          load everything there is, then exit
  tlfeed --materialize [flags]   build the text index of the events after a first load (--once)
  tlfeed --verify N [flags]      rebuild N random files from raw, compare sha256 with the files (those with
                                 cut_lines are left out), and their
                                 wait_calls rows with what the raw lines give; not seen: rows missing
                                 before the first one of a file, all of them too. Lines loaded meanwhile
                                 by a loader without the table count as problems until they expire
  tlfeed --fill-starts [flags]   give the files rows loaded before start_ts their start (tl --until reads
                                 their first lines from raw else): from the file when it is the one loaded,
                                 else from raw; --fill-rate N files a second (default 50); holds the loader
                                 lock, so it runs while the loader is stopped
  tlfeed --fill-log [flags]      write usage_log for the replies of usage within 99 days, an hour of reply
                                 times at a time from the oldest; --fill-rate N hours a second (default 2
                                 here); holds the loader lock, so it runs while the loader is stopped. A
                                 key already in the log gets only what it lacks: a repeat writes nothing
  tlfeed --check [flags]         every transcript loaded to its last line, raw, events and event_lines
                                 complete; reads all of them whole, over 10 minutes: next to other work
                                 run it under nice ionice -c3; after an install --verify N and the state
                                 file's db_through are enough

Sources are the files tl --all --codex --codex-ext reads: Claude Code transcripts with subagents and
the rollouts of worker codex sessions under --home (kind codex), and the rollouts under the Codex
session folders listed in --home/.config/akit/codex-roots (kind codex-ext; one folder per line, globs
and ~/ allowed, # comments; without the file ~/.codex/sessions). The
file is read at start: a change takes a restart. Beside the transcripts the loader stores whole the files
tl restore needs: <session>/tool-results/* and <session>/subagents/*.meta.json, up to 256 MiB each. The project of codex-ext is its cwd named as a
Claude Code project folder.

One loader per database: follow, --once and --materialize hold a lock (flock) on
tlfeed-<db>-<serverUUID>.lock in $XDG_RUNTIME_DIR/akit/tlfeed (/tmp/akit-tlfeed-<uid> when unset),
whatever --state and --home; a second loader exits at once with code 2 and the pid of the holder,
the state file untouched. The state file is written once the lock is taken (the server answered).
--verify and --check take no lock.

At start the rows of wait_calls of another generation than their file (written by a loader that knew no
gen, or kept after a stop mid-batch) are compared with raw, files for about 0.5s a pass (--once: all of them):
those that agree take the generation of their file, the rest go, and tl reads the lines of such a file.

The lines that have events go to event_lines too, without their base64: tl --raw searches them by the index of their
words. Of the files loaded before the table was there a pass fills one portion of about 64 MiB of raw (--once: all of
them), the newest files first; until a file is filled (files.el_from is 0) tl --raw reads its lines in raw.

At its start a following loader has the table files merged into one part beside the passes: old versions of its rows
cost every search. The log says how it ended; a failed merge waits for the next start and holds no lines back.

Flags:
  --url URL        ClickHouse HTTP interface (default http://127.0.0.1:18123)
  --db NAME        database (default tr); the tables are created if missing
  --home DIR       where the transcripts are (default $HOME)
  --state FILE     state file for a supervisor, rewritten every --beat; '' — none
                   (default $XDG_STATE_HOME/akit/tlfeed/state.json, ~/.local/state when unset)
  --tick D         pass period (default 5s): a line is in the base within about this period; a pass with new
                   lines is a few inserts (files twice, raw, events, event_lines, wait_calls, and the views fill replies and
                   usage) whatever the number of lines, so a longer period means fewer and larger inserts and
                   fewer parts for ClickHouse to merge
  --idle D         a file that has not grown this long releases its parser (default 1h)
  --sweep D        every known file and every folder inotify does not watch is looked at once per D,
                   changed or not (default 5m); inotify watches the Claude projects, the sessions of Codex
                   homes and those of worker tasks written to within 48h; state.db_through does not guarantee
                   freshness for older worker tasks, which are found only by this sweep, up to D late
                   (with --no-inotify, folders are polled instead, and old worker tasks still wait for the sweep)
  --rescan D       full listing of the transcripts (default 1h)
  --beat D         state file period, at most 60s (default 10s)
  --cut-images D   cut the images tools returned out of raw, at night, once a transcript is gone from the disk and was
                   last written to more than D ago (default 0: never). A small picture that says so stands in place of
                   each, the line stays JSON of the same length, and the session can still be restored and resumed. In
                   the transcripts of --codex, worker tasks, all images go, those attached to the task too. Images of
                   the user stay, and those of codex-ext. Starts at 2 GiB of such lines: raw is written anew where they
                   are. The table image_cuts has the transcripts looked at
  --held DIR       with --cut-images: a transcript also at DIR/<any>/<its path from --home> is not gone yet
  --no-inotify     find changes by polling only
  -h, --help       this help

State file fields: heartbeat, db_through (start of the last successful pass with lag_bytes zero),
home (transcript root), last_row_at (when a line was last inserted), lag_bytes (complete lines not yet
confirmed by the server), files, cut_lines (lines longer than 256 MiB, stored without the pictures and
other files inside them; files.cut_lines has them by transcript), error (last error or empty), pid, blobs_left (tool results and subagent
metadata that wait to be looked at or stored; null until they are listed after a start), blob_error (those
the last try did not store, or empty; each is tried again in 5 minutes; --once does not try again: it ends with
an error, at once when an insert of them gets no answer), wait_error (the last refused insert into
wait_complete_files, or empty), unread (transcripts that the last look could not read, each with its error;
lag_bytes does not count what they may have; null until a run has looked at every file).
`

var dbName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type options struct {
	cfg         config
	url         string
	beat        time.Duration
	materialize bool
	verify      int
	check       bool
	fillStarts  bool
	fillLog     bool
	fillRate    int
}

// fillLogRate — hours of reply times --fill-log reconciles a second unless --fill-rate says otherwise.
const fillLogRate = 2

// defaultFillRate gives --fill-log its own rate when --fill-rate is not given.
func (o *options) defaultFillRate(fs *flag.FlagSet) {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "fill-rate" })
	if o.fillLog && !given {
		o.fillRate = fillLogRate
	}
}

func parse(args []string) (options, error) {
	home, homeErr := os.UserHomeDir()
	var o options
	fs := flag.NewFlagSet("tlfeed", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.url, "url", "http://127.0.0.1:18123", "")
	fs.StringVar(&o.cfg.db, "db", "tr", "")
	fs.StringVar(&o.cfg.home, "home", home, "")
	fs.StringVar(&o.cfg.state, "state", "", "")
	fs.StringVar(&o.cfg.cpuProfile, "cpu-profile", "", "")
	fs.BoolVar(&o.cfg.once, "once", false, "")
	fs.BoolVar(&o.materialize, "materialize", false, "")
	fs.IntVar(&o.verify, "verify", 0, "")
	fs.BoolVar(&o.check, "check", false, "")
	fs.BoolVar(&o.fillStarts, "fill-starts", false, "")
	fs.BoolVar(&o.fillLog, "fill-log", false, "")
	fs.IntVar(&o.fillRate, "fill-rate", 50, "")
	fs.DurationVar(&o.cfg.tick, "tick", 5*time.Second, "")
	fs.DurationVar(&o.cfg.idle, "idle", time.Hour, "")
	fs.DurationVar(&o.cfg.sweep, "sweep", 5*time.Minute, "")
	fs.DurationVar(&o.cfg.rescan, "rescan", time.Hour, "")
	fs.DurationVar(&o.beat, "beat", 10*time.Second, "")
	fs.DurationVar(&o.cfg.cutImages, "cut-images", 0, "")
	fs.StringVar(&o.cfg.held, "held", "", "")
	noInotify := fs.Bool("no-inotify", false, "")
	if err := fs.Parse(args); err != nil {
		return o, fmt.Errorf("arguments: %w", err)
	}
	o.cfg.inotify = !*noInotify
	o.cfg.batch = 32 << 20
	o.cfg.logEvery = logEvery
	o.defaultFillRate(fs)
	switch {
	case fs.NArg() > 0:
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case !dbName.MatchString(o.cfg.db):
		return o, fmt.Errorf("bad --db %q: letters, digits and _", o.cfg.db)
	case o.cfg.home == "":
		return o, fmt.Errorf("no --home and no home folder: %w", homeErr)
	case o.verify < 0:
		return o, fmt.Errorf("--verify N: N must be above 0")
	case o.fillRate <= 0:
		return o, fmt.Errorf("--fill-rate N: N must be above 0")
	}
	if err := o.checkTimes(); err != nil {
		return o, err
	}
	modes := 0
	for _, on := range []bool{o.cfg.once, o.materialize, o.verify > 0, o.check, o.fillStarts, o.fillLog} {
		if on {
			modes++
		}
	}
	if modes > 1 {
		return o, fmt.Errorf("--once, --materialize, --verify, --check, --fill-starts and --fill-log do not go together")
	}
	o.cfg.home = filepath.Clean(o.cfg.home)
	stateGiven := false
	fs.Visit(func(f *flag.Flag) { stateGiven = stateGiven || f.Name == "state" })
	if !stateGiven { // --state '' keeps no state file
		o.cfg.state = defaultStatePath(o.cfg.home)
	}
	o.cfg.lock = lockDir()
	return o, nil
}

func (o *options) checkTimes() error {
	switch {
	case o.cfg.tick <= 0 || o.cfg.idle <= 0 || o.cfg.sweep <= 0 || o.cfg.rescan <= 0:
		return errors.New("--tick, --idle, --sweep and --rescan must be above 0")
	case o.beat <= 0 || o.beat > time.Minute:
		return errors.New("--beat must be above 0 and at most 60s")
	case o.cfg.cutImages < 0:
		return errors.New("--cut-images must not be below 0")
	case o.cfg.held != "" && o.cfg.cutImages == 0:
		return errors.New("--held goes with --cut-images")
	}
	return nil
}

func main() {
	cliout.Run("tlfeed", 1, func(stdout io.Writer) int { return run(os.Args[1:], stdout, os.Stderr) })
}

func run(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			fmt.Fprint(stdout, usage)
			return 0
		}
	}
	o, err := parse(args)
	if err != nil {
		fmt.Fprintf(stderr, "tlfeed: %v (tlfeed -h)\n", err)
		return 2
	}
	srv, err := newServer(o.url)
	if err != nil {
		fmt.Fprintf(stderr, "tlfeed: %v\n", err)
		return 2
	}
	c := &checker{srv: srv, db: o.cfg.db, home: o.cfg.home, out: stdout}
	switch {
	case o.materialize:
		id, err := serverID(context.Background(), srv)
		if err != nil {
			return result(err, false, stderr)
		}
		held, err := takeLock(lockPath(o.cfg.lock, id, o.cfg.db))
		if err != nil {
			fmt.Fprintf(stderr, "tlfeed: %v\n", err)
			return 2 // as a loader that finds the lock taken
		}
		defer filelock.Unlock(held)
		return result(c.materialize(), true, stderr)
	case o.verify > 0:
		ok, err := c.verify(o.verify)
		return result(err, ok, stderr)
	case o.check:
		ok, err := c.check()
		return result(err, ok, stderr)
	case o.fillStarts:
		return fill(o, srv, stderr, func(l *loader) (string, error) {
			fromFile, fromRaw, err := l.fillStarts(o.fillRate)
			return fmt.Sprintf("fill starts: %d from files, %d from raw", fromFile, fromRaw), err
		})
	case o.fillLog:
		return fill(o, srv, stderr, func(l *loader) (string, error) {
			hours, err := l.fillLog(o.fillRate)
			return fmt.Sprintf("fill log: %d hour(s) of replies", hours), err
		})
	}
	return load(o, srv, stderr)
}

// fill runs a --fill-* mode: no state file, the loader lock held as a loader holds it.
func fill(o options, srv *server, stderr io.Writer, do func(*loader) (string, error)) int {
	stop := make(chan struct{})
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		<-sigs
		close(stop)
	}()
	l := newLoader(o.cfg, srv, stop, stderr, newStatus(""))
	l.dirs.w = noWatch{}
	if err := l.lock(); err != nil {
		if errors.Is(err, errStopped) {
			return 1
		}
		l.logf("%v", err)
		return 2 // as a loader that finds the lock taken
	}
	start := time.Now()
	done, err := do(l)
	if err != nil {
		l.logf("%s, then %v", done, err)
		return 1
	}
	l.logf("%s in %s", done, time.Since(start).Round(time.Second))
	return 0
}

func result(err error, ok bool, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintf(stderr, "tlfeed: %v\n", err)
		return 1
	}
	if !ok {
		return 1
	}
	return 0
}

// load runs the loader (follow or --once) with the state file and signal handling.
func load(o options, srv *server, stderr io.Writer) int {
	if o.cfg.state != "" {
		if err := os.MkdirAll(filepath.Dir(o.cfg.state), 0o700); err != nil {
			fmt.Fprintf(stderr, "tlfeed: state folder: %v\n", err)
			return 2
		}
	}
	stop := make(chan struct{})
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		<-sigs
		close(stop)
	}()
	st := newStatus(o.cfg.state)
	st.forHome(o.cfg.home)
	l := newLoader(o.cfg, srv, stop, stderr, st)
	l.dirs.w = noWatch{}
	if o.cfg.inotify && !o.cfg.once {
		if w, err := newWatcher(l.logf); err == nil {
			l.dirs.w = w
		} else {
			l.logf("inotify: %v; polling only", err)
		}
	}
	defer l.dirs.w.close()
	// the lock first: a second loader leaves the state file of the first alone
	if err := l.lock(); err != nil {
		if !errors.Is(err, errStopped) {
			l.logf("%v", err)
			return 2
		}
		return 0
	}
	finished, beatDone := make(chan struct{}), make(chan struct{})
	if err := st.write(time.Now()); err != nil {
		fmt.Fprintf(stderr, "tlfeed: %v\n", err)
		return 2
	}
	go st.beat(o.beat, finished, beatDone, time.Now, l.logf)
	start := time.Now()
	var err error
	if o.cfg.once {
		err = l.once()
	} else {
		// Most of the heap, 105 MB, is the list of the files, known for good; the garbage of the passes needs half as
		// much beside it. The program holds 220 MiB with 50 and 311 with 100, at the same CPU time.
		if os.Getenv("GOGC") == "" {
			debug.SetGCPercent(50) // runtime-gc-tuning: safe — the heap is a lasting list, 311 → 220 MiB measured
		}
		err = l.follow()
	}
	close(finished)
	<-beatDone
	if o.cfg.once && err == nil {
		lag, n, _ := l.lag()
		l.logf("once: %d files, %d lines (%d bytes) and %d events inserted in %s; lag %d bytes; next: tlfeed --materialize",
			n, l.rawRows, l.rawBytes, l.evRows, time.Since(start).Round(time.Second), lag)
	}
	if err != nil && !errors.Is(err, errStopped) {
		l.logf("%v", err) // only the setup can fail here: the server is waited for
		return 2
	}
	return 0
}
