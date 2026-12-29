// Package graftjournal reads the journals of graft with `graft stats --journal`, line by line.
package graftjournal

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Query says what to read.
type Query struct {
	Journal string    // stats or admissions
	Since   time.Time // the start of the window
	Until   time.Time // its end, not included; zero: up to now
	Dir     string    // the folder graft runs in; empty: the current one
	Timeout time.Duration
}

const (
	defaultTimeout = 2 * time.Minute
	// drainWait is how long the pipes a descendant of graft has inherited are waited for after graft itself.
	drainWait = time.Second
)

// untimed is what graft says on stderr of the lines it cannot place in a window.
var untimed = regexp.MustCompile(`(\d+) line\(s\) without a readable time left out`)

// Read gives fn the lines of the journal, the oldest first, as they come: the whole output is never in memory. The
// line is valid until fn returns. A line fn refuses with an error is counted and skipped, as are the lines graft has
// left out itself; skipped is both together.
//
// The reading ends with an error when graft fails, with its stderr, and at the timeout (0: two minutes) or the end of
// ctx, also while a descendant of graft holds the output open. What fn has been given by then is incomplete.
func Read(ctx context.Context, q Query, fn func(line []byte) error) (skipped int, err error) {
	defer func() {
		if err != nil {
			skipped, err = 0, fmt.Errorf("graft stats --journal %s: %w", q.Journal, err)
		}
	}()
	if q.Timeout == 0 {
		q.Timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, q.Timeout)
	defer cancel()
	args := []string{"stats", "--journal", q.Journal, "--since", q.Since.Format(time.RFC3339Nano)}
	if !q.Until.IsZero() {
		args = append(args, "--until", q.Until.Format(time.RFC3339Nano))
	}
	cmd := exec.CommandContext(ctx, "graft", args...)
	cmd.Dir, cmd.WaitDelay = q.Dir, drainWait
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("open its output: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start: %w", err)
	}
	// The end of ctx kills graft, not a descendant that holds stdout: without closing it the reading would go on.
	defer context.AfterFunc(ctx, func() { _ = stdout.Close() })()
	skipped, readErr := lines(stdout, fn)
	late := ctx.Err()
	if readErr != nil { //nolint:silent-error-handling // returned below, with what graft says when it ends
		cancel() // nobody reads the rest, and graft would wait for a reader
	}
	waitErr := cmd.Wait()
	if readErr == nil {
		late = ctx.Err() // a descendant may hold stderr alone
	}
	if late != nil {
		readErr = late // the closed output is the deadline too
	}
	if err := errors.Join(readErr, waitErr); err != nil {
		return 0, withStderr(err, stderr.String())
	}
	for _, m := range untimed.FindAllStringSubmatch(stderr.String(), -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, withStderr(err, stderr.String())
		}
		skipped += n
	}
	return skipped, nil
}

func withStderr(err error, stderr string) error {
	if stderr = strings.TrimSpace(stderr); stderr == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, stderr)
}

// lines gives fn every line that is not blank, the last one also without a line break.
func lines(r io.Reader, fn func([]byte) error) (skipped int, err error) {
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return skipped, err
		}
		if len(bytes.TrimSpace(line)) > 0 && fn(line) != nil {
			skipped++
		}
		if errors.Is(err, io.EOF) {
			return skipped, nil
		}
	}
}
