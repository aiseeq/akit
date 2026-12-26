package secretmask

import "strings"

// IsEnvTemplate reports whether a file name is the committed template of an
// environment file: .env.example, .env.sample, .env.template or .env.dist, also
// after a name (backend.env.example), in any case of letters. Such a file is
// meant for a commit; .env and .env.local hold the values themselves.
func IsEnvTemplate(name string) bool {
	name = strings.ToLower(name)
	for _, suffix := range [...]string{".env.example", ".env.sample", ".env.template", ".env.dist"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}
