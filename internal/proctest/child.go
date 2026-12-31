package proctest

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

const childEnv = "AKIT_TEST_CHILD"

// InChild runs the calling test once more in a child process and tells the child from its parent, which has nothing left
// to do. It is for a test that changes the working folder: in the test process itself the change puts the path of the
// tree into the key of the go test cache, and no other copy of the tree finds the results of the package.
// Such a test must read no file of the module: go test does not see what a child opens.
func InChild(t *testing.T) bool {
	t.Helper()
	if os.Getenv(childEnv) != "" {
		return true
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v",
		"-test.short="+strconv.FormatBool(testing.Short()))
	cmd.Env = append(os.Environ(), childEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" ") {
		t.Errorf("in a child process: %v\n%s", err, out)
	}
	return false
}
