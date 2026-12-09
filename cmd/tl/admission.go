package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"

	"github.com/aiseeq/akit/transcript/replycache"
)

// heavyThreshold — с какого объёма чтения вызов тяжёлый: 512 МиБ — около 5 CPU-с при ~10 CPU-с на ГиБ; меньшее
// чтение не стоит ожидания в очереди машины.
var heavyThreshold int64 = 512 << 20

// lightThreads — потоки лёгкого вызова: он идёт мимо очереди, и десяток таких сразу (тёплый кэш --wait у
// нескольких агентов) не должен занять все ядра; до порога это не дольше пары секунд.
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

// admission пускает тяжёлый вызов через очередь graft: перезапускает tl под `graft exec --heavy --local` и
// отдаёт код дочернего; done — вызов уже выполнен там. Под очередью (GRAFT_THREADS задан) и для лёгкого
// чтения — done false, читать здесь.
func admission(sources []source, args []string, stdout, stderr io.Writer, cache *waitCache, replies *replycache.Cache, rejectBad bool) (int, bool, error) {
	env := map[string]string{}
	if backendFromEnv(io.Discard) == backendDB {
		env["TL_FALLBACK_CHILD"] = "1"
	}
	return admitRead(func() int64 { return readSize(sources, cache, replies, rejectBad) }, env, args, stdout, stderr)
}

// readSize is what admission weighs: the bytes of sources a files read takes past the caches.
func readSize(sources []source, cache *waitCache, replies *replycache.Cache, rejectBad bool) int64 {
	var size int64
	for _, src := range sources {
		if cache != nil && cache.valid(src.Path) || replies != nil && replies.Valid(src.Path, rejectBad) {
			continue
		}
		// Файл, пропавший после выбора, не в счёт: его ошибку чтения scan отдаст в итог, как раньше.
		if info, err := os.Stat(src.Path); err == nil {
			size += info.Size()
		}
	}
	return size
}

// admitRead — admission для чтения в readSize байт; env — переменные перезапуска под очередью.
func admitRead(readSize func() int64, env map[string]string, args []string, stdout, stderr io.Writer) (int, bool, error) {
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
		// A shadow repeat reads where its launcher put it: a repeat run again under the queue would print its answer
		// instead of comparing it.
		if os.Getenv(shadowChildEnv) != "" {
			traceAdmission(stderr, "inline", 0, "shadow-child")
			runtime.GOMAXPROCS(min(lightThreads, runtime.NumCPU()))
			return 0, false, nil
		}
		size := readSize()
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
			return exitUsage, true, fmt.Errorf("find graft: %w", err)
		}
		executable, err := os.Executable()
		if err != nil {
			return exitUsage, true, fmt.Errorf("find tl executable: %w", err)
		}
		// --local: the transcripts and the database tl reads are on this machine only.
		cmd := exec.Command(graft, append([]string{"exec", "--heavy", "--local", "--", executable}, args...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
		cmd.Env = shadowEnv(env)
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code := exit.ExitCode()
				if code == 125 {
					fmt.Fprintln(stderr, "tl: graft could not start the heavy command (exit 125)")
				}
				return code, true, nil
			}
			return exitUsage, true, fmt.Errorf("run graft: %w", err)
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
