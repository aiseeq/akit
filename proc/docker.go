package proc

import (
	"path/filepath"
	"strconv"
	"strings"
)

// DockerRun describes a docker or podman run invocation.
type DockerRun struct {
	Name          string   // --name; empty means the engine chooses a name.
	Detach        bool     // true when the container stays running after the client exits.
	Image         string   // image operand, when present.
	Cmd           []string // command operands after the image.
	GlobalOptions bool     // whether options appeared before run.
	HasImage      bool     // whether an image operand was present.
}

// dockerRunSwitches are the long options of run without a value; any other takes the next argument.
var dockerRunSwitches = map[string]bool{
	"detach": true, "disable-content-trust": true, "env-host": true, "help": true, "http-proxy": true, "init": true, "interactive": true,
	"no-healthcheck": true, "no-hostname": true, "no-hosts": true, "oom-kill-disable": true, "passwd": true, "privileged": true,
	"publish-all": true, "quiet": true, "read-only": true, "read-only-tmpfs": true, "replace": true, "rm": true,
	"rmi": true, "rootfs": true, "sig-proxy": true, "tls-verify": true, "tty": true, "unsetenv-all": true, "use-api-socket": true,
}

// dockerEngineSwitches are the same of the options before the command.
var dockerEngineSwitches = map[string]bool{
	"debug": true, "help": true, "remote": true, "syslog": true, "tls": true, "tlsverify": true, "transient-store": true,
	"version": true,
	"noout":   true, "trace": true, // podman takes them, though its help does not name them
}

// ParseDockerRun parses the arguments of a docker or podman process; false: it is not a run.
func ParseDockerRun(args []string) (DockerRun, bool) {
	var r DockerRun
	_, command, ok := DockerCommand(args)
	if !ok {
		return DockerRun{}, false
	}
	r.GlobalOptions = len(command) != len(args)-1
	i := 0
	if i < len(command) && command[i] == "container" {
		i++
	}
	if i >= len(command) || command[i] != "run" {
		return DockerRun{}, false
	}
	i = parseDockerRunOptions(command, i+1, &r)
	if i < len(command) {
		r.Image, r.Cmd, r.HasImage = command[i], command[i+1:], true
	}
	return r, true
}

// DockerCommand returns the engine and its command words after global options have been removed.
func DockerCommand(args []string) (engine string, command []string, ok bool) {
	if len(args) == 0 {
		return "", nil, false
	}
	engine = filepath.Base(args[0])
	if engine != "docker" && engine != "podman" {
		return "", nil, false
	}
	index := 1
	for index < len(args) && strings.HasPrefix(args[index], "-") {
		arg := args[index]
		if arg == "--" {
			return engine, args[index+1:], true
		}
		if dockerEngineOptionTakesValue(arg) {
			index++
		}
		index++
	}
	return engine, args[min(index, len(args)):], true
}

func dockerEngineOptionTakesValue(arg string) bool {
	if after, ok := strings.CutPrefix(arg, "--"); ok {
		key, _, joined := strings.Cut(after, "=")
		return !joined && !dockerEngineSwitches[key]
	}
	_, _, next := dockerShortOptions(arg, "Dhrv")
	return next
}

// dockerShortOptions reads a word of joined short options: the first that is not among switches takes the rest of the
// word as its value or, with next, the word after it; off — the last of the switches is turned off, as in -d=false.
func dockerShortOptions(arg, switches string) (set string, off, next bool) {
	rest := strings.TrimLeft(arg[1:], switches)
	set = strings.TrimSuffix(arg[1:], rest)
	if value, ok := strings.CutPrefix(rest, "="); ok && set != "" { // of the last switch
		on, err := strconv.ParseBool(value)
		return set, err == nil && !on, false
	}
	return set, false, len(rest) == 1
}

func parseDockerRunOptions(args []string, index int, run *DockerRun) int {
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			return index + 1
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		index = parseDockerRunOption(args, index, arg, run)
	}
	return index
}

func parseDockerRunOption(args []string, index int, arg string, run *DockerRun) int {
	if after, ok := strings.CutPrefix(arg, "--"); ok {
		key, value, joined := strings.Cut(after, "=")
		if !joined && !dockerRunSwitches[key] {
			index++
			if index < len(args) {
				value = args[index]
			}
		}
		switch key {
		case "name":
			run.Name = value
		case "detach":
			on, err := strconv.ParseBool(value)
			run.Detach = !joined || err != nil || on
		}
		return index + 1
	}
	set, off, next := dockerShortOptions(arg, "ditPq")
	if strings.Contains(set, "d") {
		run.Detach = !off || !strings.HasSuffix(set, "d")
	}
	if next {
		index++
	}
	return index + 1
}
