package secretmask

import "testing"

func TestIsEnvTemplate(t *testing.T) {
	for name, want := range map[string]bool{
		".env.example": true, ".env.sample": true, ".env.template": true, ".env.dist": true,
		"backend.env.example": true, "backend.env.dist": true, ".ENV.Example": true, "Backend.Env.DIST": true,
		".env.production.example": true, ".env.local.example": true, "backend.env.prod.Template": true, ".env.uat.eu.dist": true,
		".env.production.example.local": false, "a.environment.example": false, "credentials.json.example": false,
		".env": false, ".env.local": false, ".env.production": false, "backend.env": false,
		"env.example": false, ".env.example.local": false, ".env.example.go": false, "": false,
	} {
		if got := IsEnvTemplate(name); got != want {
			t.Errorf("IsEnvTemplate(%q) = %v, want %v", name, got, want)
		}
	}
}
