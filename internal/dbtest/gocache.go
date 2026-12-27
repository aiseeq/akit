package dbtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// PinGo keeps the caches and the settings of go where they are when a test is about to change HOME. Without it
// BuildTlfeed would build every dependency anew and download the modules.
func PinGo() error {
	names := []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"}
	out, err := exec.Command("go", append([]string{"env", "-json"}, names...)...).Output()
	if errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("go env: %w", err)
	}
	values := map[string]string{}
	if err := json.Unmarshal(out, &values); err != nil {
		return fmt.Errorf("go env: %w", err)
	}
	for _, name := range names {
		if err := os.Setenv(name, values[name]); err != nil {
			return fmt.Errorf("pin %s: %w", name, err)
		}
	}
	return nil
}
