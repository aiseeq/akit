//go:build linux

package proc_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/proc"
)

func TestDockerCommand(t *testing.T) {
	for _, tc := range []struct {
		args, engine, command string
		ok                    bool
	}{
		{"podman --syslog run compose echo", "podman", "run compose echo", true},
		{"/usr/bin/docker compose -p demo up", "docker", "compose -p demo up", true},
		{"docker --context far compose up", "docker", "compose up", true},
		{"docker --context=far compose up", "docker", "compose up", true},
		{"docker -H tcp://x compose up", "docker", "compose up", true},
		{"docker -D compose up", "docker", "compose up", true},
		{"podman --transient-store container run --name batch image", "podman", "container run --name batch image", true},
		{"podman --noout stop x", "podman", "stop x", true},
		{"podman --trace stop x", "podman", "stop x", true},
		{"docker -- run image", "docker", "run image", true},
		{"docker", "docker", "", true},
		{"docker --version", "docker", "", true},
		{"docker --context", "docker", "", true},
		{"dockerd --debug", "", "", false},
		{"", "", "", false},
	} {
		engine, command, ok := proc.DockerCommand(strings.Fields(tc.args))
		if engine != tc.engine || strings.Join(command, " ") != tc.command || ok != tc.ok {
			t.Errorf("DockerCommand(%q) = %q, %q, %v; want %q, %q, %v", tc.args, engine, command, ok, tc.engine, tc.command, tc.ok)
		}
	}
}

func ExampleDockerCommand() {
	engine, command, _ := proc.DockerCommand([]string{"podman", "--syslog", "run", "compose", "echo"})
	fmt.Println(engine, slices.Contains(command[:1], "compose"), command)
	// Output: podman false [run compose echo]
}
