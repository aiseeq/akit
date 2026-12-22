package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The full check of done is not repeated for a tree that has already passed one: done accepts a green graft merge
// or an earlier gate of done itself. It never guesses which commits are the ticket's: everything in the tree has to
// be covered, so a commit made past graft merge, or an uncommitted edit, brings the gate back.

// passDepth is how many former tips of the branch are compared with HEAD.
const passDepth = 50

// mergeReflogRE matches the reflog line of graft merge moving the trunk to the commit it has checked.
var mergeReflogRE = regexp.MustCompile(`^merge ([0-9a-f]{40,64}): Fast-forward$`)

// gatePass is a green graft gate that done ran itself on a clean tree.
type gatePass struct {
	Commit string    `json:"commit"`
	Time   time.Time `json:"time"`
}

// tip is a commit the branch pointed to, by the reflog of HEAD.
type tip struct {
	commit, subject string
	at              time.Time
}

// passedCheck names the green check that covers everything in the tree, "" when there is none.
func passedCheck(root string) (string, error) {
	head, err := cleanHead(root)
	if err != nil || head == "" {
		return "", err
	}
	tips, err := formerTips(root)
	if err != nil {
		return "", err
	}
	own, err := readGatePass(root)
	if err != nil {
		return "", err
	}
	for i, t := range tips[:min(passDepth, len(tips))] {
		same, err := sameCode(root, t.commit, head)
		if err != nil || !same {
			return "", err
		}
		if t.commit == own.Commit {
			return fmt.Sprintf("graft gate: зачтён гейт прошлого tk done, %s, %s", shortCommit(t.commit), own.Time.Local().Format("2006-01-02 15:04")), nil
		}
		m := mergeReflogRE.FindStringSubmatch(t.subject)
		if m == nil || m[1] != t.commit {
			continue
		}
		var before time.Time
		if i+1 < len(tips) {
			before = tips[i+1].at
		}
		merged, err := greenMerge(root, trunkMove{at: t.at, before: before})
		if err != nil {
			return "", err
		}
		if merged {
			return fmt.Sprintf("graft gate: зачтён graft merge, %s, %s", shortCommit(t.commit), t.at.Local().Format("2006-01-02 15:04")), nil
		}
	}
	return "", nil
}

func shortCommit(commit string) string { return commit[:min(8, len(commit))] }

// cleanHead returns HEAD when the tree holds nothing but that commit, "" otherwise. Ticket files do not count: done
// and every other tk command write them.
func cleanHead(root string) (string, error) {
	status, err := gitOutput(root, "status", "--porcelain", "-z", "--no-renames", "--untracked-files=normal")
	if err != nil {
		return "", err
	}
	for entry := range strings.SplitSeq(status, "\x00") {
		if entry != "" && (len(entry) < 4 || !ticketPath(entry[3:])) {
			return "", nil
		}
	}
	head, err := gitOutput(root, "rev-parse", "HEAD")
	return strings.TrimSpace(head), err
}

func ticketPath(path string) bool {
	return path == "docs/tasks" || strings.HasPrefix(path, "docs/tasks/")
}

// sameCode reports whether two commits differ in ticket files only.
func sameCode(root, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	names, err := gitOutput(root, "diff", "--name-only", "--no-renames", "-z", a, b)
	if err != nil {
		return false, err
	}
	for name := range strings.SplitSeq(names, "\x00") {
		if name != "" && !ticketPath(name) {
			return false, nil
		}
	}
	return true, nil
}

// trunkMove is when the trunk came to a commit and when it had moved the time before, zero for its first move.
type trunkMove struct {
	at, before time.Time
}

// formerTips lists the reflog of HEAD, newest first: the tips compared with HEAD and one more, the move before them.
func formerTips(root string) ([]tip, error) {
	out, err := gitOutput(root, "reflog", "show", "-n", strconv.Itoa(passDepth+1), "--date=unix", "--format=%H%x00%gd%x00%gs", "HEAD")
	if err != nil {
		return nil, err
	}
	var tips []tip
	for line := range strings.Lines(out) {
		commit, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00")
		selector, subject, _ := strings.Cut(rest, "\x00")
		_, stamp, _ := strings.Cut(selector, "@{")
		seconds, err := strconv.ParseInt(strings.TrimSuffix(stamp, "}"), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read reflog time %q: %w", selector, err)
		}
		tips = append(tips, tip{commit: commit, subject: subject, at: time.Unix(seconds, 0)})
	}
	return tips, nil
}

func gitOutput(root string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return "", fmt.Errorf("git %s: %s", args[0], firstLine(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

// graftRun is the part of graft's stats record done reads: a finished command or a finished task of one. Run is the
// same for a command and its tasks.
type graftRun struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Task    string    `json:"task"`
	Top     string    `json:"top"`
	Project string    `json:"project"`
	Exit    *int      `json:"exit"`
	Run     string    `json:"run"`
}

// greenMerge reports whether graft recorded a graft merge in root that made the move: the first one after its own green
// gate and before its end. A trunk moved by hand while a graft merge waits, finds nothing to do or finishes is not
// checked by it. The journal is rotated: stats.jsonl is the newest file, then .1, .2 and so on.
func greenMerge(root string, move trunkMove) (bool, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return false, fmt.Errorf("find graft stats: %w", err)
	}
	base := filepath.Join(cache, "graft", "stats.jsonl")
	for i := 0; ; i++ {
		path := base
		if i > 0 {
			path += "." + strconv.Itoa(i)
		}
		found, older, err := mergeInStats(path, root, move)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil || found || older {
			return found, err
		}
	}
}

// mergeInStats looks for the merge in one file; older says that the file begins before the merge ended, so the files
// rotated earlier cannot hold it.
func mergeInStats(path, root string, move trunkMove) (found, older bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, false, fmt.Errorf("read graft stats: %w", err)
	}
	defer f.Close()
	gates := mergeGates{}
	first := true
	for r := bufio.NewReaderSize(f, 1<<16); ; {
		line, readErr := r.ReadBytes('\n')
		if first || bytes.Contains(line, []byte(`"top":"merge`)) {
			var run graftRun
			// A torn or foreign line proves nothing: the gate runs if the merge is not found.
			if json.Unmarshal(line, &run) == nil && gates.made(run, root, move) {
				return true, false, nil
			}
			if first {
				older = !run.Time.IsZero() && run.Time.Before(move.at)
				first = false
			}
		}
		if errors.Is(readErr, io.EOF) {
			return false, older, nil
		}
		if readErr != nil {
			return false, false, fmt.Errorf("read graft stats: %w", readErr)
		}
	}
}

// mergeGates holds when the green gate of each graft merge ended, by run.
type mergeGates map[string]time.Time

// made takes the next record and reports whether it is the green end of a graft merge in root that made the move. The
// reflog keeps whole seconds: a move before it within the second of the gate's end could be the merge's own, so it
// does not count.
func (g mergeGates) made(run graftRun, root string, move trunkMove) bool {
	if run.Exit == nil || *run.Exit != 0 {
		return false
	}
	if run.Kind == "task" && run.Task == "gate" && run.Top == "merge" {
		g[run.Run] = run.Time.Truncate(time.Second)
		return false
	}
	gate, ok := g[run.Run]
	return ok && run.Kind == "command" && run.Project == root &&
		move.before.Before(gate) && !move.at.Before(gate) && !move.at.After(run.Time)
}

// gatePassPath is where done keeps the last commit its own gate passed on in a tree.
func gatePassPath(root string) (string, error) {
	log, err := gateLogPath(root, "")
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(log, "-.log") + ".passed.json", nil
}

func readGatePass(root string) (gatePass, error) {
	var pass gatePass
	path, err := gatePassPath(root)
	if err != nil {
		return pass, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return pass, nil
	}
	if err != nil {
		return pass, fmt.Errorf("read the last passed gate: %w", err)
	}
	if err := json.Unmarshal(b, &pass); err != nil {
		return gatePass{}, fmt.Errorf("read the last passed gate %s: %w", path, err)
	}
	return pass, nil
}

// writeGatePass remembers the commit done's own gate has just passed on: later tickets closed on the same code do not
// repeat it. The tree has to be the clean commit both before and after the gate.
func writeGatePass(root, before string, started time.Time) error {
	if before == "" {
		return nil
	}
	after, err := cleanHead(root)
	if err != nil || after != before {
		return err
	}
	path, err := gatePassPath(root)
	if err != nil {
		return err
	}
	b, err := json.Marshal(gatePass{Commit: before, Time: started})
	if err != nil {
		return fmt.Errorf("encode the passed gate: %w", err)
	}
	return writeTask(path, string(b)+"\n")
}
