package secretmask

import "strings"

// IsEnvTemplate reports whether a file name is the committed template of an
// environment file: .env.example, .env.sample, .env.template or .env.dist, also
// after a name (backend.env.example) and for one environment
// (.env.production.example), in any case of letters. Such a file is meant for
// a commit; .env and .env.local hold the values themselves.
func IsEnvTemplate(name string) bool {
	name = strings.ToLower(name)
	for _, suffix := range [...]string{".example", ".sample", ".template", ".dist"} {
		if of, ok := strings.CutSuffix(name, suffix); ok {
			return strings.HasSuffix(of, ".env") || strings.Contains(of, ".env.")
		}
	}
	return false
}
