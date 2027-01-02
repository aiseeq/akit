//go:build linux

package proc

import (
	"slices"
	"testing"
)

func TestParseDockerRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want DockerRun
		ok   bool
	}{
		{"docker basic", []string{"docker", "run", "--rm", "--network", "host", "--name", "box", "image", "sh", "-c", "true"}, DockerRun{Name: "box", Image: "image", Cmd: []string{"sh", "-c", "true"}, HasImage: true}, true},
		{"a value that looks like an option", []string{"docker", "run", "-e", "--name", "box", "image"}, DockerRun{Image: "box", Cmd: []string{"image"}, HasImage: true}, true},
		{"options after the image", []string{"docker", "run", "-edebug=1", "image", "-d"}, DockerRun{Image: "image", Cmd: []string{"-d"}, HasImage: true}, true},
		{"podman run without image", []string{"podman", "run", "--rm"}, DockerRun{}, true},
		{"container form", []string{"docker", "container", "run", "-itv", "/a:/b", "--name=box", "image"}, DockerRun{Name: "box", Image: "image", HasImage: true}, true},
		{"options before run", []string{"docker", "--log-level", "error", "-D", "run", "--new-option", "value", "--name", "box", "image"}, DockerRun{Name: "box", Image: "image", HasImage: true, GlobalOptions: true}, true},
		{"another context", []string{"docker", "-c", "remote", "run", "--name", "box", "image"}, DockerRun{Name: "box", Image: "image", HasImage: true, GlobalOptions: true}, true},
		{"podman switches", []string{"podman", "--syslog", "-r", "run", "image"}, DockerRun{Image: "image", HasImage: true, GlobalOptions: true}, true},
		{"podman hidden switches", []string{"podman", "--noout", "run", "alpine"}, DockerRun{Image: "alpine", HasImage: true, GlobalOptions: true}, true},
		{"joined engine options", []string{"docker", "-DH", "tcp://example.invalid:2375", "run", "--name", "box", "image"}, DockerRun{Name: "box", Image: "image", HasImage: true, GlobalOptions: true}, true},
		{"engine value in the word", []string{"docker", "-lerror", "run", "image"}, DockerRun{Image: "image", HasImage: true, GlobalOptions: true}, true},
		{"not detached", []string{"docker", "run", "-d=false", "image"}, DockerRun{Image: "image", HasImage: true}, true},
		{"no longer detached", []string{"docker", "run", "-d", "-d=false", "image"}, DockerRun{Image: "image", HasImage: true}, true},
		{"not detached, long", []string{"docker", "run", "--detach=0", "image"}, DockerRun{Image: "image", HasImage: true}, true},
		{"podman environment", []string{"podman", "run", "--env-host", "--name", "box", "image"}, DockerRun{Name: "box", Image: "image", HasImage: true}, true},
		{"podman root folder", []string{"podman", "run", "--rootfs", "/srv/root", "sh"}, DockerRun{Image: "/srv/root", Cmd: []string{"sh"}, HasImage: true}, true},
		{"podman flags", []string{"podman", "--remote", "run", "--replace", "--rmi", "--name", "box", "image"}, DockerRun{Name: "box", Image: "image", HasImage: true, GlobalOptions: true}, true},
		{"detach", []string{"docker", "run", "-dit", "image"}, DockerRun{Detach: true, Image: "image", HasImage: true}, true},
		{"image command boundary", []string{"docker", "run", "image", "--name", "wrong"}, DockerRun{Image: "image", Cmd: []string{"--name", "wrong"}, HasImage: true}, true},
		{"missing image", []string{"docker", "run", "--rm"}, DockerRun{}, true},
		{"other command", []string{"docker", "exec", "box", "run"}, DockerRun{}, false},
		{"other executable", []string{"engine", "run", "image"}, DockerRun{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseDockerRun(tc.args)
			if ok != tc.ok || got.Name != tc.want.Name || got.Detach != tc.want.Detach || got.Image != tc.want.Image ||
				got.GlobalOptions != tc.want.GlobalOptions || got.HasImage != tc.want.HasImage || !slices.Equal(got.Cmd, tc.want.Cmd) {
				t.Fatalf("ParseDockerRun(%q) = %+v, %v; want %+v, %v", tc.args, got, ok, tc.want, tc.ok)
			}
		})
	}
}
