package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/gitroot"
)

// The full check of done is not repeated for code that has already passed one: done accepts any green graft gate, of a
// merge, a release, an install or its own, whose commit differs from HEAD in ticket files only. It never guesses which
// commits are the ticket's: everything in the tree has to be covered, so a commit past the gate, or an uncommitted
// edit, brings it back.

// passFiles is how many of the newest files of graft's journal are searched. Graft starts a new one every 20 MiB, half
// a day of heavy work, and tickets are closed within hours of the gate: older files would only add to the wait.
const passFiles = 3

// gateRecord is the part of a line of graft's journal done reads. Commit is there only when the gate checked that
// commit and nothing else: graft leaves it out for a dirty tree and for a HEAD that moved.
type gateRecord struct {
	Time   time.Time `json:"time"`
	Kind   string    `json:"kind"`
	Task   string    `json:"task"`
	In     string    `json:"in,omitempty"`
	Top    string    `json:"top"`
	Commit string    `json:"commit"`
	Exit   int       `json:"exit"`
	Run    string    `json:"run"`
}

// passedCheck names the green gate that covers everything in the tree, "" when there is none. The last gate of the
// code decides: a red one after a green one brings the gate back.
func passedCheck(root string) (string, error) {
	head, err := cleanHead(root)
	if err != nil || head == "" {
		return "", err
	}
	own, err := gatePassPath(root)
	if err != nil {
		return "", err
	}
	last, err := lastGate(root, head, own)
	if err != nil {
		return "", err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("find graft stats: %w", err)
	}
	// The journal is rotated: stats.jsonl is the newest file, then .1, .2 and so on.
	path := filepath.Join(cache, "graft", "stats.jsonl")
	for i := range passFiles {
		name := path
		if i > 0 {
			name += "." + strconv.Itoa(i)
		}
		gate, err := lastGate(root, head, name)
		if err != nil {
			return "", err
		}
		if gate.Commit != "" {
			if gate.Time.After(last.Time) {
				last = gate
			}
			break
		}
	}
	if last.Commit == "" || last.Exit != 0 {
		return "", nil
	}
	return fmt.Sprintf("graft gate: зачтён graft %s, %s, %s", cmp.Or(last.Top, "gate"), last.Commit[:min(8, len(last.Commit))], last.Time.Local().Format("2006-01-02 15:04")), nil
}

// lastGate returns the last gate in one file that checked the code of head, zero when there is none or no file.
func lastGate(root, head, path string) (gateRecord, error) {
	var last gateRecord
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return last, nil
	}
	if err != nil {
		return last, fmt.Errorf("read passed gates: %w", err)
	}
	gates, failed := map[string]gateRecord{}, map[string]bool{}
	for line := range bytes.Lines(b) {
		g := gateRecord{Exit: -1}
		// A torn or foreign line proves nothing: the gate runs if no other is found.
		if !bytes.Contains(line, []byte(`"gate"`)) && !bytes.Contains(line, []byte(`"merge"`)) || json.Unmarshal(line, &g) != nil {
			continue
		}
		// While a release is frozen graft lets a gate pass over a failed advisory task. A merge runs more checks after
		// its gate, and they can fail.
		if g.Run != "" && g.Exit != 0 && (g.In == "gate" || g.Top == "merge") {
			failed[g.Run] = true
		}
		if g.Task == "gate" && g.Commit != "" && (g.Kind == "task" || g.Kind == "cache-hit") {
			gates[g.Commit] = g
		}
	}
	for commit, g := range gates {
		if failed[g.Run] {
			g.Exit = cmp.Or(g.Exit, 1)
			gates[commit] = g
		}
	}
	if len(gates) == 0 {
		return last, nil
	}
	same, err := sameCode(root, head, gates)
	for _, commit := range same {
		if g := gates[commit]; g.Time.After(last.Time) {
			last = g
		}
	}
	return last, err
}

// sameCode lists the commits that differ from head in ticket files only. One git compares them all: the journal is
// shared by every project of the machine, and git passes over a commit this repository does not have.
func sameCode(root, head string, gates map[string]gateRecord) ([]string, error) {
	var in strings.Builder
	for commit := range gates {
		fmt.Fprintf(&in, "%s %s\n", commit, head)
	}
	out, err := gitOutput(root, strings.NewReader(in.String()), "diff-tree", "--stdin", "--always", "-r", "--raw", "--", ".", ":(exclude)docs/tasks", ":(exclude)docs/tasks-archive")
	if err != nil {
		return nil, err
	}
	// Each commit is a line, and the files it differs in follow it, each after a colon.
	var same []string
	commit := ""
	for line := range strings.SplitSeq(out, "\n") {
		if commit != "" && !strings.HasPrefix(line, ":") {
			same = append(same, commit)
		}
		commit = ""
		if _, ok := gates[line]; ok {
			commit = line
		}
	}
	return same, nil
}

// cleanHead returns HEAD when the tree holds nothing but that commit, "" otherwise. Ticket files do not count: done
// and every other tk command write them.
func cleanHead(root string) (string, error) {
	status, err := gitOutput(root, nil, "status", "--porcelain", "-z", "--no-renames", "--untracked-files=normal")
	if err != nil {
		return "", err
	}
	for entry := range strings.SplitSeq(status, "\x00") {
		if entry != "" && (len(entry) < 4 || !ticketPath(entry[3:])) {
			return "", nil
		}
	}
	head, err := gitOutput(root, nil, "rev-parse", "HEAD")
	return strings.TrimSpace(head), err
}

func ticketPath(path string) bool {
	return path == "docs/tasks" || strings.HasPrefix(path, "docs/tasks/") || strings.HasPrefix(path, "docs/tasks-archive/")
}

func gitOutput(root string, stdin io.Reader, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cleanEnv, err := gitroot.CleanLocalEnv(os.Environ())
	if err != nil {
		return "", fmt.Errorf("read Git local environment names: %w", err)
	}
	cmd.Env = cleanEnv
	cmd.Stdin = stdin
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return "", fmt.Errorf("git %s: %s", args[0], firstLine(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

// gatePassPath is where done keeps the last commit its own gate passed on in a tree.
func gatePassPath(root string) (string, error) {
	log, err := gateLogPath(root, "")
	return strings.TrimSuffix(log, "-.log") + ".passed.json", err
}

// writeGatePass remembers the commit done's own gate has just passed on. Graft names no commit in a tree with ignored
// sources, a Go file in node_modules is enough, and without this record every ticket there would repeat the gate. The
// tree has to be the clean commit both before and after the gate.
func writeGatePass(root, before string) error {
	after, err := cleanHead(root)
	if err != nil || before == "" || after != before {
		return err
	}
	path, err := gatePassPath(root)
	if err != nil {
		return err
	}
	b, err := json.Marshal(gateRecord{Time: time.Now(), Kind: "task", Task: "gate", Commit: before})
	if err != nil {
		return fmt.Errorf("encode the passed gate: %w", err)
	}
	return writeTask(path, string(b)+"\n")
}
