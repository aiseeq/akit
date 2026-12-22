// Package glintconf reads the user configuration of glint (<config dir>/glint/config.yaml) for the programs that need
// it besides glint.
package glintconf

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

// TicketsDir returns tickets_dir of the configuration as it is written there, "" when the key is missing.
func TicketsDir(data []byte) (string, error) {
	var config struct {
		TicketsDir string `yaml:"tickets_dir"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return "", fmt.Errorf("glint user config: %w", err)
	}
	return config.TicketsDir, nil
}
