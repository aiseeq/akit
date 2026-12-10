package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPageShotDetectsFontShownOnlyAfterFullHeightResize(t *testing.T) {
	page := `<!doctype html><html><head><style>
html,body{margin:0}body{min-height:1400px;font-family:"Golos Text",sans-serif}#late{display:none;font-family:Georgia}
@media (min-height:1000px){#late{display:block}}
</style><script>window.Gazette={}</script></head><body><p id=late>revealed on resize</p></body></html>`
	path := filepath.Join(t.TempDir(), "full-height-font.html")
	if err := os.WriteFile(path, []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPageShotHelperProcess$")
	cmd.Env = append(os.Environ(), "PAGE_SHOT_HELPER_ARGS="+strings.Join([]string{"--at", "0s", "--out", out, path}, "\n"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitLayout {
		t.Fatalf("page-shot exit = %v, want code %d; stdout=%q stderr=%q", err, exitLayout, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "шрифт вне набора") || !strings.Contains(stderr.String(), `"revealed on resize"`) || !strings.Contains(stderr.String(), "Georgia") {
		t.Fatalf("missing resize-only font finding in stderr: %q", stderr.String())
	}
}
