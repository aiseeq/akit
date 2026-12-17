package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
)

// heavyThreshold — с какого объёма чтения вызов тяжёлый: 512 МиБ — около 5 CPU-с при ~10 CPU-с на ГиБ; меньшее
// чтение не стоит ожидания в очереди машины.
var heavyThreshold int64 = 512 << 20

// lightThreads caps the CPU use of small queries outside the queue.
const lightThreads = 2

const admissionTraceEnv = "TL_ADMISSION_TRACE"
const admissionTraceFileEnv = "TL_ADMISSION_TRACE_FILE"

func traceAdmission(stderr io.Writer, decision string, bytes int64, reason string) {
	var trace io.Writer
	if path := os.Getenv(admissionTraceFileEnv); path != "" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintf(stderr, "tl admission trace: %v\n", err)
			return
		}
		defer f.Close()
		trace = f
	} else if os.Getenv(admissionTraceEnv) != "" {
		trace = stderr
	}
	if trace != nil {
		fmt.Fprintf(trace, "tl admission: decision=%s local_bytes=%d threshold_bytes=%d reason=%s\n", decision, bytes, heavyThreshold, reason)
	}
}

// admitRead restarts large queries under graft. When done is true the caller returns its exit code.
func admitRead(size int64, env map[string]string, args []string, stdout, stderr io.Writer) (int, bool, error) {
	threads, set, err := configuredThreads()
	if err != nil {
		return exitUsage, true, err
	}
	if set {
		// Под очередью потоки — столько, сколько дала очередь: иначе фоновые и простаивающие воркеры GC
		// займут все ядра сверх воркеров scan.
		runtime.GOMAXPROCS(threads)
		traceAdmission(stderr, "inline", 0, "graft-threads-set")
	}
	if !set {
		if size < heavyThreshold {
			traceAdmission(stderr, "inline", size, "below-threshold")
			runtime.GOMAXPROCS(min(lightThreads, runtime.NumCPU()))
			return 0, false, nil
		}
		traceAdmission(stderr, "queue", size, "at-or-above-threshold")
		graft, err := exec.LookPath("graft")
		if err != nil {
			if errors.Is(err, exec.ErrNotFound) {
				fmt.Fprintln(stderr, "tl: graft not in PATH, reading without the machine queue")
				return 0, false, nil
			}
			return exitRead, true, fmt.Errorf("find graft: %w", err)
		}
		executable, err := os.Executable()
		if err != nil {
			return exitRead, true, fmt.Errorf("find tl executable: %w", err)
		}
		// --local: the database and wait selection are on this machine only.
		cmd := exec.Command(graft, append([]string{"exec", "--heavy", "--local", "--", executable}, args...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
		cmd.Env = append(os.Environ(), "TL_BACKEND=")
		for key, value := range env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code := exit.ExitCode()
				if code == 125 {
					fmt.Fprintln(stderr, "tl: graft could not start the heavy command (exit 125)")
				}
				return code, true, nil
			}
			return exitRead, true, fmt.Errorf("run graft: %w", err)
		}
		return 0, true, nil
	}
	return 0, false, nil
}

func configuredThreads() (int, bool, error) {
	raw, ok := os.LookupEnv("GRAFT_THREADS")
	if !ok {
		return 0, false, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, true, fmt.Errorf("invalid GRAFT_THREADS %q: want a positive integer", raw)
	}
	return min(n, runtime.NumCPU()), true, nil
}

func scanWorkerCount() int {
	threads, set, err := configuredThreads()
	if err == nil && set {
		return threads
	}
	return max(1, runtime.NumCPU()/2)
}
