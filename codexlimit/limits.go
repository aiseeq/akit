// Package codexlimit reads the weekly account limits from the Codex app server.
package codexlimit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/transcript"
)

// WeekMins is the length of a weekly rate limit window in minutes.
const WeekMins = 10080

// DefaultAccount is the name of the login in ~/.codex.
const DefaultAccount = "work"

// Account is a Codex login on this host: its CODEX_HOME and the auth file there, which a logged-out account lacks.
type Account struct {
	Name string
	Home string
	Auth string
}

// Accounts lists the logins of the home folder in the order of transcript.CodexRootsFile: ~/.codex and the folders
// ~/.codex-NAME whose sessions it names, there or not. Without that file it is ~/.codex alone. A line of the file that is
// wrong is in the error, the logins of the others are returned with it.
func Accounts(home string) ([]Account, error) {
	roots, err := transcript.CodexRoots(home)
	var out []Account
	for _, root := range roots {
		dir, last := filepath.Split(root)
		dir = filepath.Clean(dir)
		if last != "sessions" || filepath.Dir(dir) != filepath.Clean(home) {
			continue
		}
		name, ok := strings.CutPrefix(filepath.Base(dir), ".codex")
		if name == "" {
			name = "-" + DefaultAccount
		}
		if name, dashed := strings.CutPrefix(name, "-"); ok && dashed && name != "" && !strings.ContainsAny(name, `*?[\`) {
			if at := slices.IndexFunc(out, func(a Account) bool { return a.Name == name }); at >= 0 {
				if out[at].Home != dir {
					err = errors.Join(err, fmt.Errorf("codex accounts: %s and %s are both %s", out[at].Home, dir, name))
				}
				continue
			}
			out = append(out, Account{Name: name, Home: dir, Auth: filepath.Join(dir, "auth.json")})
		}
	}
	return out, err
}

// Resets describes credits that can reset the current rate limit window early.
type Resets struct {
	Available int               `json:"availableCount"`
	Credits   []json.RawMessage `json:"credits"`
	// Known is false when the answer had no rateLimitResetCredits at all, so a
	// missing report is not read as zero resets.
	Known bool `json:"-"`
}

// Limits contains the weekly account limits reported by the app server.
type Limits struct {
	UsedPercent          float64
	WindowMins           int
	ResetsAt             time.Time
	PlanType             string
	AccountID            string
	OrdinaryUsageAllowed bool
	Resets               Resets
}

// Options configures optional hooks for a codexlimit request.
type Options struct {
	// Started is called once with cmd.Process.Pid immediately after cmd.Start succeeds,
	// in the same goroutine and before the first request. It is not called if Start fails.
	Started func(pid int)
	// ExitWait is how long the server may take to end by itself after the answer, once its input is closed: a method
	// that makes it write its files is cut otherwise. Zero stops it at once; a server that stays longer, or past the
	// deadline of the context, is stopped.
	ExitWait time.Duration
}

// answer is the JSON-RPC envelope; each request decodes its own result, so a field
// of one method's result never affects the parsing of another.
type answer struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type rateLimitsResult struct {
	OrdinaryUsageAllowed bool `json:"ordinaryUsageAllowed"`
	RateLimits           struct {
		Primary *struct {
			UsedPercent        float64 `json:"usedPercent"`
			WindowDurationMins int     `json:"windowDurationMins"`
			ResetsAt           int64   `json:"resetsAt"`
		} `json:"primary"`
		PlanType string `json:"planType"`
	} `json:"rateLimits"`
	AccountID string  `json:"accountId"`
	Resets    *Resets `json:"rateLimitResetCredits"`
}

const initializeRequests = "{\"id\":1,\"method\":\"initialize\",\"params\":{\"clientInfo\":{\"name\":\"akit\",\"title\":\"akit\",\"version\":\"0\"}}}\n" +
	"{\"method\":\"initialized\"}\n"

// StopWaitDelay is how long stopping waits for the server's output copies after the
// kill; Read and Consume set it as cmd.WaitDelay when the caller left that zero.
const StopWaitDelay = time.Second

// Read starts cmd, reads the weekly account limits, and stops the app server.
func Read(ctx context.Context, cmd *exec.Cmd) (Limits, error) {
	return ReadWith(ctx, cmd, Options{})
}

// ReadWith is Read with options: opts.Started receives the PID of the started app server.
func ReadWith(ctx context.Context, cmd *exec.Cmd, opts Options) (Limits, error) {
	raw, err := Ask(ctx, cmd, "account/rateLimits/read", nil, opts)
	if err != nil {
		return Limits{}, err
	}
	var result rateLimitsResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return Limits{}, fmt.Errorf("codexlimit: decode rate limits: %w", err)
	}
	return parseAnswer(result)
}

// maxExitWait is the longest wait proc.StopChild takes.
const maxExitWait = 24 * time.Hour

// Ask starts cmd, an app server, asks it one method and returns the raw result; params is a JSON value, or empty for a
// method without them. An answer without a result is an error, like an error the server tells.
func Ask(ctx context.Context, cmd *exec.Cmd, method string, params json.RawMessage, opts Options) (json.RawMessage, error) {
	// The server reads a request to the end of the line, and Marshal leaves no line breaks of params.
	request, err := json.Marshal(struct {
		ID     int             `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params,omitempty"`
	}{2, method, params})
	if err != nil {
		return nil, fmt.Errorf("codexlimit: request %s: %w", method, err)
	}
	return exchange(ctx, cmd, string(request), opts)
}

// exchange sends an app-server request and returns the raw result of its answer,
// stopping cmd on every started path.
//
// An answer read before the context ended is returned even if stopping the server
// outlives the context: for a consume request that answer means the credit is spent.
func exchange(ctx context.Context, cmd *exec.Cmd, request string, opts Options) (response json.RawMessage, retErr error) {
	// A context that has already ended never starts the server, so no request is sent.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("codexlimit: context ended before start: %w", err)
	}
	if opts.ExitWait < 0 || opts.ExitWait > maxExitWait {
		return nil, fmt.Errorf("codexlimit: ExitWait %s is not between 0 and %s", opts.ExitWait, maxExitWait)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codexlimit: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		if closeErr := stdin.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close stdin pipe: %w", closeErr))
		}
		return nil, fmt.Errorf("codexlimit: stdout pipe: %w", err)
	}
	// Killing the server does not close a stdout or stderr copy held by a process it
	// started; without a bound Wait would block on that copy past the context.
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = StopWaitDelay
	}
	if err := cmd.Start(); err != nil {
		if closeErr := stdin.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close stdin pipe: %w", closeErr))
		}
		if closeErr := stdout.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close stdout pipe: %w", closeErr))
		}
		return nil, fmt.Errorf("codexlimit: start app-server: %w", err)
	}
	defer func() {
		if err := stop(ctx, cmd, stdin, opts.ExitWait); err != nil {
			response = nil
			if retErr == nil {
				retErr = err
			} else {
				retErr = errors.Join(retErr, err)
			}
		}
	}()
	// After the deferred stop, so a hook that panics still leaves no server running.
	if opts.Started != nil {
		opts.Started(cmd.Process.Pid)
	}

	// The write runs aside: a server that does not read stdin would otherwise block it
	// past the context, and stop would never run. Closing stdin in stop ends a blocked write.
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(stdin, initializeRequests+request+"\n")
		written <- err
	}()
	a, err := readAnswer(ctx, stdout, written)
	if err != nil {
		return nil, err
	}
	if a.Error != nil {
		return nil, fmt.Errorf("codexlimit: %s", strings.TrimSpace(a.Error.Message))
	}
	if len(a.Result) == 0 || string(a.Result) == "null" {
		return nil, errors.New("codexlimit: answer has no result")
	}
	return a.Result, nil
}

func readAnswer(ctx context.Context, stdout io.Reader, written <-chan error) (answer, error) {
	// The scanner sends exactly one result — the answer with id 2, a read error, or
	// the end of output — into a buffered channel, so the send never blocks and an
	// answer once scanned is never dropped; the goroutine ends when stop closes stdout.
	type scanResult struct {
		a   answer
		err error
	}
	result := make(chan scanResult, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			var a answer
			if json.Unmarshal(scanner.Bytes(), &a) != nil || a.ID != 2 {
				continue
			}
			result <- scanResult{a: a}
			// A server that ends by itself must not block on a full pipe; the read ends with the server.
			if _, err := io.Copy(io.Discard, stdout); err != nil { //nolint:silent-error-handling // The answer is told already, and stop closes this pipe under the read.
				return
			}
			return
		}
		if err := scanner.Err(); err != nil {
			result <- scanResult{err: fmt.Errorf("codexlimit: read app-server output: %w", err)}
			return
		}
		result <- scanResult{err: errors.New("codexlimit: app-server closed stdout without an answer")}
	}()

	for {
		select {
		case <-ctx.Done():
			// select picks at random among ready cases: an answer already scanned wins.
			select {
			case got := <-result:
				return got.a, got.err
			default:
			}
			return answer{}, fmt.Errorf("codexlimit: no answer before context ended: %w", ctx.Err())
		case err := <-written:
			if err != nil {
				return answer{}, fmt.Errorf("codexlimit: write requests: %w", err)
			}
			written = nil // a nil channel never fires again
		case got := <-result:
			return got.a, got.err
		}
	}
}

// stop closes the input of the server and ends its process tree, after up to exitWait for it to end by itself, but not past
// the deadline of the context.
func stop(ctx context.Context, cmd *exec.Cmd, stdin io.Closer, exitWait time.Duration) error {
	var errs []error
	closeInput := func() error { // a failure is told, and the server is stopped all the same
		if err := stdin.Close(); err != nil {
			errs = append(errs, fmt.Errorf("codexlimit: close stdin: %w", err))
		}
		return nil
	}
	if deadline, ok := ctx.Deadline(); ok {
		exitWait = max(0, min(exitWait, time.Until(deadline)))
	}
	if _, err := proc.StopChild(cmd.Process.Pid, exitWait, closeInput); err != nil {
		errs = append(errs, fmt.Errorf("codexlimit: stop app-server: %w", err))
	}
	var exit *exec.ExitError
	// ErrWaitDelay only says an output copy held by another process was cut; the server is gone.
	if err := cmd.Wait(); err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) {
		errs = append(errs, fmt.Errorf("codexlimit: wait for app-server: %w", err))
	}
	return errors.Join(errs...)
}

func parseAnswer(r rateLimitsResult) (Limits, error) {
	if r.RateLimits.Primary == nil {
		return Limits{}, errors.New("codexlimit: answer has no primary rate limit")
	}
	p := r.RateLimits.Primary
	if p.WindowDurationMins != WeekMins {
		return Limits{}, fmt.Errorf("codexlimit: window is %d minutes, want %d", p.WindowDurationMins, WeekMins)
	}
	var resets Resets
	if r.Resets != nil {
		resets = *r.Resets
		resets.Known = true
	}
	return Limits{
		UsedPercent:          p.UsedPercent,
		WindowMins:           p.WindowDurationMins,
		ResetsAt:             time.Unix(p.ResetsAt, 0),
		PlanType:             r.RateLimits.PlanType,
		AccountID:            r.AccountID,
		OrdinaryUsageAllowed: r.OrdinaryUsageAllowed,
		Resets:               resets,
	}, nil
}
