package proc

import (
	"path/filepath"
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
	"detach": true, "disable-content-trust": true, "help": true, "init": true, "interactive": true,
	"no-healthcheck": true, "no-hosts": true, "oom-kill-disable": true, "privileged": true,
	"publish-all": true, "quiet": true, "read-only": true, "replace": true, "rm": true,
	"rmi": true, "sig-proxy": true, "tls-verify": true, "tty": true, "use-api-socket": true,
}

// dockerEngineSwitches are the same of the options before the command.
var dockerEngineSwitches = map[string]bool{
	"debug": true, "help": true, "remote": true, "syslog": true, "tls": true, "tlsverify": true, "transient-store": true,
	"version": true,
}

// ParseDockerRun parses the arguments of a docker or podman process; false: it is not a run.
func ParseDockerRun(args []string) (DockerRun, bool) {
	var r DockerRun
	i, globalOptions, ok := dockerRunStart(args)
	if !ok {
		return DockerRun{}, false
	}
	r.GlobalOptions = globalOptions
	if i < len(args) && args[i] == "container" {
		i++
	}
	if i >= len(args) || args[i] != "run" {
		return DockerRun{}, false
	}
	i = parseDockerRunOptions(args, i+1, &r)
	if i < len(args) {
		r.Image, r.Cmd, r.HasImage = args[i], args[i+1:], true
	}
	return r, true
}

func dockerRunStart(args []string) (index int, globalOptions, ok bool) {
	if len(args) == 0 {
		return 0, false, false
	}
	engine := filepath.Base(args[0])
	if engine != "docker" && engine != "podman" {
		return 0, false, false
	}
	index = 1
	for index < len(args) && strings.HasPrefix(args[index], "-") {
		globalOptions = true
		arg := args[index]
		if arg == "--" {
			return index + 1, globalOptions, true
		}
		if dockerEngineOptionTakesValue(arg) {
			index++
		}
		index++
	}
	return index, globalOptions, true
}

func dockerEngineOptionTakesValue(arg string) bool {
	if after, ok := strings.CutPrefix(arg, "--"); ok {
		key, _, joined := strings.Cut(after, "=")
		return !joined && !dockerEngineSwitches[key]
	}
	return arg == "-H" || arg == "-c" || arg == "-l"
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
			run.Detach = !joined || value != "false"
		}
		return index + 1
	}
	rest := strings.TrimLeft(arg[1:], "ditPq")
	run.Detach = run.Detach || strings.Contains(strings.TrimSuffix(arg, rest), "d")
	if len(rest) == 1 {
		index++
	}
	return index + 1
}
