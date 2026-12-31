package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/filelock"
	"github.com/aiseeq/akit/v2/internal/dbtest"
	"github.com/aiseeq/akit/v2/pause"
	"github.com/aiseeq/akit/v2/proc"
)

//go:embed config.xml
var config string

const (
	startLimit = time.Minute     // for the server to answer
	stopGrace  = 2 * time.Second // for interrupted tests to remove what they made
	logTail    = 4 << 10
)

// newFolder makes a folder in parent, which it holds locked, and removes the folders nobody holds: a run that was killed
// leaves its own.
func newFolder(ctx context.Context, parent string) (dir string, release func() error, err error) {
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", nil, fmt.Errorf("make: %w", err)
	}
	// one run at a time sweeps and makes its folder: a new one is not locked yet
	all, err := filelock.Lock(ctx, filepath.Join(parent, "lock"), filelock.Exclusive)
	if err != nil {
		return "", nil, err
	}
	defer filelock.Unlock(all)
	old, err := filepath.Glob(filepath.Join(parent, "run-*"))
	if err != nil {
		return "", nil, fmt.Errorf("list: %w", err)
	}
	for _, path := range old {
		held, err := hold(path)
		if errors.Is(err, filelock.ErrBusy) || errors.Is(err, os.ErrNotExist) { // in use, or its run has just ended
			continue
		}
		if err != nil {
			return "", nil, err
		}
		err = os.RemoveAll(path)
		filelock.Unlock(held)
		if err != nil {
			return "", nil, fmt.Errorf("remove one of an earlier run: %w", err)
		}
	}
	if dir, err = os.MkdirTemp(parent, "run-"); err != nil {
		return "", nil, fmt.Errorf("make: %w", err)
	}
	held, err := hold(dir)
	if err != nil {
		return "", nil, errors.Join(err, os.RemoveAll(dir))
	}
	return dir, func() error {
		defer filelock.Unlock(held)
		return os.RemoveAll(dir)
	}, nil
}

func hold(dir string) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("hold: %w", err)
	}
	if err := filelock.TryLockFile(f, filelock.Exclusive); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

type server struct {
	bin, dir, url string
	cmd           *exec.Cmd
	ended         chan struct{} // closed when the process has ended, waitErr is set by then
	waitErr       error
}

// start runs a server in dir. A port taken between the look for a free one and the start of the server gets another try.
func start(ctx context.Context, bin, dir string) (*server, error) {
	var failed error
	for range 3 {
		srv, err := startOnce(ctx, bin, dir)
		if err == nil {
			return srv, nil
		}
		failed = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, failed
}

func startOnce(ctx context.Context, bin, dir string) (*server, error) {
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "config.xml")
	text := strings.NewReplacer("{dir}", dir, "{port}", strconv.Itoa(port)).Replace(config)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return nil, fmt.Errorf("settings of ClickHouse: %w", err)
	}
	out, err := os.Create(filepath.Join(dir, "output"))
	if err != nil {
		return nil, fmt.Errorf("output of ClickHouse: %w", err)
	}
	cmd := exec.Command(bin, "server", "--config-file="+path)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	// the watchdog is a second process, which the signal of the kernel would kill alone
	cmd.Env = append(os.Environ(), "CLICKHOUSE_WATCHDOG_ENABLE=0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := errors.Join(cmd.Start(), out.Close()); err != nil {
		return nil, fmt.Errorf("start ClickHouse: %w", err)
	}
	srv := &server{bin: bin, dir: dir, url: "http://127.0.0.1:" + strconv.Itoa(port), cmd: cmd, ended: make(chan struct{})}
	go func() {
		srv.waitErr = cmd.Wait()
		close(srv.ended)
	}()
	if err := srv.ready(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("ClickHouse %s did not start: %w\n%s", bin, err, srv.said()), srv.stop())
	}
	return srv, nil
}

// The ports freePort takes: below the range the system gives a listener that names none. There a test server that listens
// between the look and the start of ClickHouse would get the port, and the questions of ready.
const firstPort, endPort = 20000, 32768

func freePort() (int, error) {
	var busy error
	for range 100 {
		port := firstPort + rand.IntN(endPort-firstPort)
		l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
		if err == nil {
			return port, l.Close()
		}
		busy = err
	}
	return 0, fmt.Errorf("free port: %w", busy)
}

// ready waits until the server of this folder answers: another one may have taken the port.
func (s *server) ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeoutCause(ctx, startLimit, fmt.Errorf("no answer in %s", startLimit))
	defer cancel()
	want := filepath.Join(s.dir, "data") + "/"
	for {
		path, err := s.ask(ctx, "SELECT path FROM system.disks WHERE name = 'default'")
		if err == nil && path != want {
			return fmt.Errorf("%s answers for the folder %q", s.url, path)
		}
		if err == nil {
			return nil
		}
		select {
		case <-s.ended:
			return fmt.Errorf("it ended: %w", errors.Join(s.waitErr, err))
		default:
		}
		if pause.For(ctx, 50*time.Millisecond) != nil {
			return errors.Join(context.Cause(ctx), err)
		}
	}
}

func (s *server) ask(ctx context.Context, query string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+"/?query="+url.QueryEscape(query), nil)
	if err != nil {
		return "", fmt.Errorf("ask ClickHouse: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("ask ClickHouse: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, logTail))
	if err != nil {
		return "", fmt.Errorf("answer of ClickHouse: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(body))
	}
	return strings.TrimSpace(string(body)), nil
}

// said is the end of what the server wrote to its output and its log.
func (s *server) said() string {
	var text []byte
	for _, name := range []string{"output", "server.log"} {
		data, err := os.ReadFile(filepath.Join(s.dir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			data = []byte(err.Error() + "\n")
		}
		text = append(text, data[max(0, len(data)-logTail):]...)
	}
	return string(text)
}

// test runs the command with every address of a database pointing at this server, and without the modes that compare the
// database of the machine with its files.
func (s *server) test(ctx context.Context, command []string) (int, error) {
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), dbtest.ServerEnv+"="+s.url, "AKIT_CLICKHOUSE_BIN="+s.bin,
		"TL_CLICKHOUSE_URL="+s.url, "TL_CLICKHOUSE_DB=default", "TRANSCRIPTDB_LIVE=", "TRANSCRIPT_READER_LIVE=")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := proc.CancelByStop(cmd, stopGrace, syscall.SIGINT); err != nil {
		return failed, err
	}
	err := cmd.Run()
	if ctx.Err() != nil {
		return interrupted, errors.New("interrupted")
	}
	select {
	case <-s.ended:
		return failed, fmt.Errorf("ClickHouse ended during the tests: %v\n%s", errors.Join(s.waitErr, err), s.said())
	default:
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.Exited() {
		return exit.ExitCode(), nil
	}
	if err != nil {
		return failed, fmt.Errorf("run the tests: %w", err)
	}
	return 0, nil
}

// stop kills the server: its data goes with the folder, there is nothing to save.
func (s *server) stop() error {
	select {
	case <-s.ended:
		return nil
	default:
	}
	_, err := proc.StopCmd(s.cmd, 0, syscall.SIGKILL)
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("stop ClickHouse: %w", err)
	}
	<-s.ended
	return nil
}
