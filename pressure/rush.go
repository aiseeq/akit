package pressure

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/aiseeq/akit/v2/filelock"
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
	// Branches are path.Match patterns: the rush is for the work trees whose current branch matches one of them.
	// Empty means every work tree of the project.
	Branches []string `json:"branches,omitempty"`
}

// CheckRushBranch tells why pattern cannot select branches.
func CheckRushBranch(pattern string) error {
	if pattern == "" {
		return errors.New("must not be empty")
	}
	if strings.ContainsFunc(pattern, unicode.IsSpace) {
		return errors.New("a branch name has no spaces: one pattern each")
	}
	if strings.HasPrefix(pattern, "refs/") {
		return errors.New("must match the short branch name, without refs/heads/")
	}
	_, err := path.Match(pattern, "")
	return err
}

func checkRushBranches(patterns []string) error {
	for _, pattern := range patterns {
		if err := CheckRushBranch(pattern); err != nil {
			return fmt.Errorf("rush mode branch %q: %w", pattern, err)
		}
	}
	return nil
}

// Covers reports whether the rush is for the work tree dir is in: a tree of its repository and, when the rush names
// Branches, on a matching branch. A tree with a detached HEAD is on none. Quiet mode is not considered.
func (r Rush) Covers(dir string) (bool, error) { return r.covers(dir, headBranch) }

// CoversBranch is Covers for a tree that works for branch whatever its HEAD is, such as the detached tree in which a
// merge of the branch is checked. An empty branch means none.
func (r Rush) CoversBranch(dir, branch string) (bool, error) {
	return r.covers(dir, func(repository) (string, error) { return branch, nil })
}

func (r Rush) covers(dir string, branchOf func(repository) (string, error)) (bool, error) {
	repo, err := rushRepository(dir)
	if errors.Is(err, ErrNotRepository) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if repo.common != r.Project {
		return false, nil
	}
	if len(r.Branches) == 0 {
		return true, nil
	}
	branch, err := branchOf(repo)
	if err != nil || branch == "" {
		return false, err
	}
	for _, pattern := range r.Branches {
		matched, err := path.Match(pattern, branch)
		if err != nil {
			return false, fmt.Errorf("branch pattern %q: %w", pattern, err)
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

// headBranch is the current branch of a work tree, empty with a detached HEAD.
func headBranch(repo repository) (string, error) {
	head, err := os.ReadFile(filepath.Join(repo.gitDir, "HEAD"))
	if err != nil {
		return "", fmt.Errorf("read HEAD: %w", err)
	}
	branch, ok := strings.CutPrefix(strings.TrimSpace(string(head)), "ref: refs/heads/")
	if !ok {
		return "", nil
	}
	if branch == ".invalid" {
		return "", fmt.Errorf("%s: the branch is not in HEAD with the reftable format", repo.tree)
	}
	return branch, nil
}

// RushPath returns the configured path of the rush state file.
func RushPath() (string, error) { return StatePath("rush") }

// SetRush validates the repository and atomically stores a rush mode.
func SetRush(path string, rush Rush) error {
	if rush.Ticket == "" || rush.TicketStamp == "" || rush.Since.IsZero() {
		return errors.New("rush mode: ticket, ticket stamp and since are required")
	}
	if err := checkRushBranches(rush.Branches); err != nil {
		return err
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

func withRushLock(path string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create rush state directory: %w", err)
	}
	f, err := filelock.Lock(context.Background(), path+".lock", filelock.Exclusive)
	if err != nil {
		return fmt.Errorf("rush state: %w", err)
	}
	defer filelock.Unlock(f)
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
	if err := checkRushBranches(rush.Branches); err != nil {
		return Rush{}, fmt.Errorf("%s: %w", path, err)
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
	repo, err := rushRepository(dir)
	if err != nil {
		return "", err
	}
	return primaryRoot(repo.common, repo.tree)
}

// RushCommonDir returns the canonical git common directory identifying dir's project.
func RushCommonDir(dir string) (string, error) {
	repo, err := rushRepository(dir)
	return repo.common, err
}

// repository is the git metadata of one work tree: tree is its root, gitDir its own metadata (HEAD), common what all
// trees of the repository share.
type repository struct{ tree, gitDir, common string }

func rushRepository(dir string) (repository, error) {
	found, err := gitroot.Read(dir)
	if errors.Is(err, gitroot.ErrNotRepository) || errors.Is(err, syscall.ENOTDIR) {
		return repository{}, fmt.Errorf("%s: %w", dir, ErrNotRepository)
	}
	if err != nil {
		return repository{}, fmt.Errorf("git metadata %s: %w", dir, err)
	}
	return repository{tree: found.Root, gitDir: found.GitDir, common: found.CommonDir}, nil
}

func canonicalCommonDir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("common dir must be absolute: %q", path)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolve common dir %s: %w", path, err)
	}
	if err := gitroot.CheckGitDir(resolved); err != nil {
		return "", fmt.Errorf("invalid common dir %s: %w", resolved, err)
	}
	return filepath.Clean(resolved), nil
}

// primaryRoot is the main checkout of the repository, read without running git: a rush is looked up by every program
// that waits for the machine. gitroot.MainWorktree asks git.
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
	fallbackRepo, err := gitroot.Read(fallback)
	if err != nil {
		return "", false, fmt.Errorf("git metadata %s: %w", fallback, err)
	}
	if fallbackRepo.GitDir == common {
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
		candidateRepo, err := gitroot.Read(candidate)
		if err != nil {
			return "", false, fmt.Errorf("git metadata %s: %w", marker, err)
		}
		resolvedCandidate, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", false, fmt.Errorf("resolve worktree candidate %s: %w", candidate, err)
		}
		if candidateRepo.Root != resolvedCandidate || candidateRepo.CommonDir != common || candidateRepo.GitDir != common {
			continue
		}
		if match != "" {
			return "", false, fmt.Errorf("multiple primary worktree candidates for %s", common)
		}
		match = resolvedCandidate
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
	// RushEligible means the rush applies to this work tree.
	RushEligible
	// RushQuiet means this work tree has the rush, but quiet mode takes precedence over it.
	RushQuiet
	// RushOtherProject means the active rush belongs to another repository or to other branches of this one.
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

// InRush distinguishes quiet override and a work tree the rush is not for from an applicable rush. Rush concerns only
// its own project and branches: any other directory gets RushOtherProject in quiet mode too, and obeys quiet by its own
// admission.
func InRush(dir string, now time.Time) (RushDecision, Rush, error) {
	return inRush(now, func(rush Rush) (bool, error) { return rush.Covers(dir) })
}

// InRushBranch is InRush for a tree that works for branch whatever its HEAD is (Rush.CoversBranch).
func InRushBranch(dir, branch string, now time.Time) (RushDecision, Rush, error) {
	return inRush(now, func(rush Rush) (bool, error) { return rush.CoversBranch(dir, branch) })
}

func inRush(now time.Time, covers func(Rush) (bool, error)) (RushDecision, Rush, error) {
	rush, active, err := CurrentRush(now)
	if err != nil {
		return RushInactive, rush, err
	}
	if !active {
		return RushInactive, rush, nil
	}
	covered, err := covers(rush)
	if err != nil {
		return RushInactive, rush, err
	}
	if !covered {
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
