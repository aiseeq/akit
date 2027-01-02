//go:build linux

package proc_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aiseeq/akit/v2/proc"
)

func TestUserManagerCgroup(t *testing.T) {
	if got, want := proc.UserManagerCgroup("/sys/fs/cgroup", 1000), "/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

func ExampleUserManagerCgroup() {
	fmt.Println(proc.UserManagerCgroup("/sys/fs/cgroup", 1000))
	// Output: /sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service
}

// The heavy slices of a user, however deep the slices above them are.
func ExampleSlicesBelow() {
	root, err := os.MkdirTemp("", "cgroup")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(root)
	manager := proc.UserManagerCgroup(root, 1000)
	if err := os.MkdirAll(filepath.Join(manager, "app.slice", "app-tests.slice", "app-tests-heavy.slice"), 0o755); err != nil {
		fmt.Println(err)
		return
	}
	slices, err := proc.SlicesBelow(manager, "-heavy.slice")
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, slice := range slices {
		fmt.Println(filepath.Base(slice))
	}
	// Output: app-tests-heavy.slice
}

func TestSlicesBelow(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{
		"top-heavy.slice/run.scope",
		"app.slice/app-x.slice/app-x-heavy.slice/job.scope",
		"app.slice/app-x.slice/app-x-heavy.slice/app-x-heavy-y-heavy.slice", // its own limit, inside another
		"app.slice/app-light.slice",
		"app.slice/tool.service/inner-heavy.slice", // below a service, not a slice
		"plain/inner-heavy.slice",
	} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file-heavy.slice"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := proc.SlicesBelow(root, "-heavy.slice")
	want := []string{
		filepath.Join(root, "app.slice/app-x.slice/app-x-heavy.slice"),
		filepath.Join(root, "app.slice/app-x.slice/app-x-heavy.slice/app-x-heavy-y-heavy.slice"),
		filepath.Join(root, "top-heavy.slice"),
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%q, %v; want %q", got, err, want)
	}
	if got, err := proc.SlicesBelow(filepath.Join(root, "missing"), "-heavy.slice"); err != nil || len(got) != 0 {
		t.Errorf("without the folder: %q, %v", got, err)
	}
}
