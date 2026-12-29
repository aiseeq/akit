package gitroot

import "slices"

// CleanLocalEnvPreservingConfig removes repository bindings while keeping Git command-line configuration.
func CleanLocalEnvPreservingConfig(environ []string) ([]string, error) {
	names, err := LocalEnvVars()
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(names, func(name string) bool {
		return name == "GIT_CONFIG_COUNT" || name == "GIT_CONFIG_PARAMETERS"
	})
	return Without(environ, names), nil
}
