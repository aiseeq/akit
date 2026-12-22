package pressure

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/gitroot"
	"github.com/aiseeq/akit/v2/taskstate"
)

// ErrNotRepository indicates that a directory has no valid git repository metadata.
var ErrNotRepository = errors.New("not inside a git repository")

// Rush identifies a repository by its canonical git common dir and a ticket by creation stamp and saved slug.
type Rush struct {
	ID          string    `json:"id"`
	Project     string    `json:"project"`
	Root        string    `json:"root"`
	Ticket      string    `json:"ticket"`
	TicketStamp string    `json:"ticket_stamp"`
	Since       time.Time `json:"since"`
	By          string    `json:"by,omitempty"`
	Why         string    `json:"why,omitempty"`
}

// RushPath returns the configured path of the rush state file.
func RushPath() (string, error) { return StatePath("rush") }

// SetRush validates the repository and atomically stores a rush mode.
func SetRush(path string, rush Rush) error {
	if rush.Ticket == "" || rush.TicketStamp == "" || rush.Since.IsZero() {
		return errors.New("rush mode: ticket, ticket stamp and since are required")
	}
	root, err := RushProject(rush.Project)
	if err != nil {
		return fmt.Errorf("rush mode project: %w", err)
	}
	common, err := RushCommonDir(root)
	if err != nil {
		return fmt.Errorf("rush mode project: %w", err)
	}
	rush.Project, rush.Root = common, root
	rush.Since = rush.Since.UTC().Truncate(time.Second)
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return fmt.Errorf("generate rush id: %w", err)
	}
	rush.ID = hex.EncodeToString(id[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("rush mode: %w", err)
	}
	data, err := json.Marshal(rush)
	if err != nil {
		return fmt.Errorf("rush mode: %w", err)
	}
	return withRushLock(path, func() error { return writeReplace(path, append(data, '\n')) })
}

// ClearRush removes the rush mode state file.
func ClearRush(path string) error {
	return withRushLock(path, func() error { return removeQuiet(path) })
}

// ClearRushIfSame removes a closed mode only when it is still the state observed by the caller.
func ClearRushIfSame(path string, expected Rush) (bool, error) {
	cleared := false
	err := withRushLock(path, func() error {
		current, err := ReadRush(path)
		if err != nil {
			return err
		}
		if current.ID == "" || current.ID != expected.ID || current.Project == "" {
			return nil
		}
		if err := removeQuiet(path); err != nil {
			return err
		}
		cleared = true
		return nil
	})
	return cleared, err
}

func withRushLock(path string, fn func() error) (retErr error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create rush state directory: %w", err)
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open rush lock: %w", err)
	}
	defer func() {
		if err := f.Close(); retErr == nil && err != nil {
			retErr = fmt.Errorf("close rush lock: %w", err)
		}
	}()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock rush state: %w", err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

// ReadRush reads and validates a rush mode state file. A missing file means inactive.
func ReadRush(path string) (Rush, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return Rush{}, nil
	} else if err != nil {
		return Rush{}, fmt.Errorf("rush mode state: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Rush{}, fmt.Errorf("rush mode state: %w", err)
	}
	var rush Rush
	if err := json.Unmarshal(data, &rush); err != nil {
		return Rush{}, fmt.Errorf("rush mode state %s: %w", path, err)
	}
	if rush.ID == "" || rush.Project == "" || rush.Root == "" || rush.Ticket == "" || rush.TicketStamp == "" || rush.Since.IsZero() {
		return Rush{}, fmt.Errorf("rush mode state %s: id, project, root, ticket, ticket_stamp and since are required", path)
	}
	common, err := canonicalCommonDir(rush.Project)
	if err != nil {
		return Rush{}, fmt.Errorf("rush mode state project: %w", err)
	}
	rush.Project = common
	root, err := filepath.EvalSymlinks(rush.Root)
	if err != nil {
		return Rush{}, fmt.Errorf("resolve rush root: %w", err)
	}
	rush.Root = filepath.Clean(root)
	return rush, nil
}

// RushProject returns the primary working tree root for the git common dir containing dir.
func RushProject(dir string) (string, error) {
	common, markerRoot, err := rushRepository(dir)
	if err != nil {
		return "", err
	}
	return primaryRoot(common, markerRoot)
}

// RushCommonDir returns the canonical git common directory identifying dir's project.
func RushCommonDir(dir string) (string, error) {
	common, _, err := rushRepository(dir)
	return common, err
}

func rushRepository(dir string) (common, markerRoot string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", fmt.Errorf("resolve directory %s: %w", dir, err)
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", fmt.Errorf("resolve directory %s: %w", abs, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", "", fmt.Errorf("stat directory %s: %w", abs, err)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("%s: %w", abs, ErrNotRepository)
	}
	for current := abs; ; current = filepath.Dir(current) {
		marker := filepath.Join(current, ".git")
		_, err := os.Lstat(marker)
		if err == nil {
			empty, err := emptyDir(marker)
			if err != nil {
				return "", "", fmt.Errorf("git metadata %s: %w", marker, err)
			}
			if !empty {
				_, common, err := readGitDirs(marker)
				if err != nil {
					return "", "", fmt.Errorf("git metadata %s: %w", marker, err)
				}
				return common, current, nil
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", fmt.Errorf("inspect git marker %s: %w", marker, err)
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
	}
	return "", "", fmt.Errorf("%s: %w", abs, ErrNotRepository)
}

// emptyDir reports whether path is a directory with nothing in it. Git takes an empty .git for no repository and looks
// further up; a sandbox leaves such a directory in a shared temporary directory while it runs.
func emptyDir(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("stat marker: %w", err)
	}
	if !info.IsDir() {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, fmt.Errorf("open marker: %w", err)
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read marker: %w", err)
	}
	return false, nil
}

func canonicalCommonDir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("common dir must be absolute: %q", path)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolve common dir %s: %w", path, err)
	}
	if err := validGitDir(resolved); err != nil {
		return "", fmt.Errorf("invalid common dir %s: %w", resolved, err)
	}
	return filepath.Clean(resolved), nil
}

func readGitDirs(marker string) (gitDir, common string, err error) {
	info, err := os.Stat(marker)
	if err != nil {
		return "", "", fmt.Errorf("stat marker: %w", err)
	}
	gitDir = marker
	if !info.IsDir() {
		data, err := os.ReadFile(marker)
		if err != nil {
			return "", "", fmt.Errorf("read marker: %w", err)
		}
		line := strings.TrimSpace(string(data))
		if !strings.HasPrefix(line, "gitdir:") {
			return "", "", errors.New("invalid .git file")
		}
		gitDir = strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if gitDir == "" {
			return "", "", errors.New("empty gitdir")
		}
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(filepath.Dir(marker), gitDir)
		}
	}
	gitDir, err = filepath.EvalSymlinks(filepath.Clean(gitDir))
	if err != nil {
		return "", "", fmt.Errorf("resolve gitdir: %w", err)
	}
	if err := validGitDir(gitDir); err != nil {
		return "", "", fmt.Errorf("invalid gitdir: %w", err)
	}
	common = gitDir
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err == nil {
		common = strings.TrimSpace(string(data))
		if common == "" {
			return "", "", errors.New("empty commondir")
		}
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("read commondir: %w", err)
	}
	common, err = filepath.EvalSymlinks(filepath.Clean(common))
	if err != nil {
		return "", "", fmt.Errorf("resolve commondir: %w", err)
	}
	if err := validGitCommonDir(common); err != nil {
		return "", "", fmt.Errorf("invalid commondir: %w", err)
	}
	return gitDir, filepath.Clean(common), nil
}

func validGitDir(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if !info.IsDir() {
		return errors.New("not a directory")
	}
	head, err := os.ReadFile(filepath.Join(path, "HEAD"))
	if err != nil {
		return fmt.Errorf("read HEAD: %w", err)
	}
	line := strings.TrimSpace(string(head))
	if strings.HasPrefix(line, "ref: refs/") {
		return nil
	}
	if len(line) != 40 && len(line) != 64 {
		return errors.New("invalid HEAD")
	}
	if _, err := hex.DecodeString(line); err != nil {
		return fmt.Errorf("invalid detached HEAD: %w", err)
	}
	return nil
}

func validGitCommonDir(path string) error {
	if err := validGitDir(path); err != nil {
		return err
	}
	for _, name := range []string{"objects", "refs"} {
		info, err := os.Stat(filepath.Join(path, name))
		if err != nil {
			return fmt.Errorf("stat %s: %w", name, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", name)
		}
	}
	return nil
}

func primaryRoot(common, fallback string) (string, error) {
	if main := gitroot.MainFromCommon(common); main != "" {
		return main, nil
	}
	config := filepath.Join(common, "config")
	file, err := os.Open(config)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("open git config %s: %w", config, err)
	}
	if err == nil {
		defer file.Close()
		root, found, scanErr := configWorktree(file)
		if scanErr != nil {
			return "", fmt.Errorf("read git config %s: %w", config, scanErr)
		}
		if found {
			if !filepath.IsAbs(root) {
				root = filepath.Join(common, root)
			}
			root, err = filepath.EvalSymlinks(root)
			if err != nil {
				return "", fmt.Errorf("resolve configured worktree %s: %w", root, err)
			}
			info, err := os.Stat(root)
			if err != nil {
				return "", fmt.Errorf("stat configured worktree %s: %w", root, err)
			}
			if !info.IsDir() {
				return "", fmt.Errorf("configured worktree %s is not a directory", root)
			}
			return filepath.Clean(root), nil
		}
	}
	if fallback != "" {
		if root, found, err := siblingWorktreeRoot(common, fallback); err != nil {
			return "", err
		} else if found {
			return root, nil
		}
		if _, err := os.Stat(filepath.Join(common, "worktrees")); err == nil {
			return "", fmt.Errorf("cannot reliably locate primary checkout for linked worktree %s", fallback)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspect worktree administration directory: %w", err)
		}
		return filepath.Clean(fallback), nil
	}
	return common, nil
}

// siblingWorktreeRoot finds the primary checkout for a separate git directory
// when Git has no core.worktree setting. Git records linked worktrees under
// common/worktrees, while the primary checkout's .git file points back to the
// common directory. Check sibling checkout markers without invoking git.
func siblingWorktreeRoot(common, fallback string) (string, bool, error) {
	fallbackMarker := filepath.Join(fallback, ".git")
	fallbackGitDir, _, err := readGitDirs(fallbackMarker)
	if err != nil {
		return "", false, fmt.Errorf("git metadata %s: %w", fallbackMarker, err)
	}
	if fallbackGitDir == common {
		return filepath.Clean(fallback), true, nil
	}
	if _, err := os.Stat(filepath.Join(common, "worktrees")); errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	} else if err != nil {
		return "", false, fmt.Errorf("inspect worktree administration directory: %w", err)
	}
	entries, err := os.ReadDir(filepath.Dir(fallback))
	if err != nil {
		return "", false, fmt.Errorf("read worktree parent %s: %w", filepath.Dir(fallback), err)
	}
	var match string
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == filepath.Base(fallback) {
			continue
		}
		candidate := filepath.Join(filepath.Dir(fallback), entry.Name())
		marker := filepath.Join(candidate, ".git")
		if _, err := os.Lstat(marker); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", false, fmt.Errorf("inspect git marker %s: %w", marker, err)
		}
		candidateGitDir, candidateCommon, err := readGitDirs(marker)
		if err != nil {
			return "", false, fmt.Errorf("git metadata %s: %w", marker, err)
		}
		if candidateCommon != common || candidateGitDir != common {
			continue
		}
		if match != "" {
			return "", false, fmt.Errorf("multiple primary worktree candidates for %s", common)
		}
		match = candidate
	}
	if match == "" {
		return "", false, nil
	}
	return filepath.Clean(match), true, nil
}

func configWorktree(file *os.File) (string, bool, error) {
	scanner := bufio.NewScanner(file)
	core := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			core = strings.EqualFold(strings.TrimSpace(line[1:len(line)-1]), "core")
			continue
		}
		if !core || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(strings.TrimSpace(key), "worktree") {
			value = strings.Trim(strings.TrimSpace(value), "\"'")
			if value == "" {
				return "", false, errors.New("empty core.worktree")
			}
			return value, true, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", false, fmt.Errorf("read git config: %w", err)
	}
	return "", false, nil
}

// RushDecision explains why the configured rush mode does or does not apply to a directory.
type RushDecision uint8

const (
	// RushInactive means no valid, open rush ticket is configured.
	RushInactive RushDecision = iota
	// RushEligible means the rush applies to this project's repository.
	RushEligible
	// RushQuiet means this project has the rush, but quiet mode takes precedence over it.
	RushQuiet
	// RushOtherProject means the active rush belongs to another repository.
	RushOtherProject
)

// CurrentRush rereads state and the ticket on every call. A closed ticket returns inactive with its state,
// allowing busy to remove the state file while read-only consumers leave it untouched.
func CurrentRush(_ time.Time) (Rush, bool, error) {
	path, err := RushPath()
	if err != nil {
		return Rush{}, false, err
	}
	rush, err := ReadRush(path)
	if err != nil || rush.Project == "" {
		return rush, false, err
	}
	ticket, err := taskstate.FindByCreationStamp(rush.Root, rush.TicketStamp, rush.Ticket)
	if err != nil {
		return rush, false, fmt.Errorf("rush ticket %s (%s): %w", rush.Ticket, rush.TicketStamp, err)
	}
	if taskstate.ClosedStatus(ticket.Status) {
		return rush, false, nil
	}
	return rush, true, nil
}

// InRush distinguishes quiet override and a different common dir from an applicable rush. Rush concerns only its own
// project: any other directory gets RushOtherProject in quiet mode too, and obeys quiet by its own admission.
func InRush(dir string, now time.Time) (RushDecision, Rush, error) {
	rush, active, err := CurrentRush(now)
	if err != nil {
		return RushInactive, rush, err
	}
	if !active {
		return RushInactive, rush, nil
	}
	common, err := RushCommonDir(dir)
	if errors.Is(err, ErrNotRepository) {
		return RushOtherProject, rush, nil
	}
	if err != nil {
		return RushInactive, rush, err
	}
	if common != rush.Project {
		return RushOtherProject, rush, nil
	}
	quietPath, err := QuietPath()
	if err != nil {
		return RushInactive, rush, err
	}
	quietUntil, err := ReadQuiet(quietPath)
	if err != nil {
		return RushInactive, rush, err
	}
	if now.Before(quietUntil) {
		return RushQuiet, rush, nil
	}
	return RushEligible, rush, nil
}
