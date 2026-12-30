package limitrefusal

import (
	"strings"
	"testing"
)

func TestClassifyAcceptance(t *testing.T) {
	tests := []struct {
		name string
		text string
		want Classification
	}{
		{"account usage limit", "usage limit", Classification{AccountCredits: true}},
		{"mixed rate quota and gateway", "429 quota 402", Classification{Tempo: true, GatewayBalance: true}},
		{"gateway insufficient funds", "insufficient_funds", Classification{GatewayBalance: true}},
		{"tempo alone", "429", Classification{Tempo: true}},
		{"no limit", "request failed", Classification{}},
		{"disk quota by its code", "EDQUOT: disk quota exceeded", Classification{}},
		{"disk quota of a write", "write /tmp/x: disk quota exceeded", Classification{}},
		{"disk quota of strerror", "cp: Disk quota exceeded", Classification{}},
		{"disk and account quota", "disk quota exceeded; quota exceeded", Classification{AccountCredits: true}},
		{"disk quota and usage limit", "usage limit; disk quota exceeded", Classification{AccountCredits: true}},
		{"disk and quota on two lines", "no space on disk\nquota exceeded", Classification{AccountCredits: true}},
		{"quota error name", "insufficient_quota", Classification{AccountCredits: true}},
		{"current quota", "You exceeded your current quota", Classification{AccountCredits: true}},
		{"bare quota", "quota exceeded", Classification{AccountCredits: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Classify(tt.text)
			if got != tt.want {
				t.Fatalf("Classify(%q) = %+v, want %+v", tt.text, got, tt.want)
			}
			if got.IsLimit() != (tt.want != (Classification{})) {
				t.Errorf("IsLimit() = %v, want %v", got.IsLimit(), tt.want != (Classification{}))
			}
		})
	}
}

// These rows preserve every text sample used to exercise a refusal classifier
// in llmark, dream, and chooks. Class labels follow each source's semantics.
func TestSourceSamples(t *testing.T) {
	tests := []struct {
		source string
		text   string
		want   Classification
	}{
		{"llmark credits", "out of credits", Classification{AccountCredits: true}},
		{"session limit", "You've hit your session limit", Classification{AccountCredits: true}},
		{"llmark credits", "You've hit your usage limit", Classification{AccountCredits: true}},
		{"llmark credits", "exceeded your quota", Classification{AccountCredits: true}},
		{"llmark tempo mixed", "429: out of credits", Classification{Tempo: true}},
		{"llmark tempo mixed", "rate limit: usage limit", Classification{Tempo: true}},
		{"llmark tempo mixed", "too many requests; quota exceeded", Classification{Tempo: true}},
		{"llmark other", "401 Unauthorized", Classification{}},
		{"llmark other", "500 Internal Server Error", Classification{}},
		{"llmark other", "network connection reset", Classification{}},
		{"llmark outcome", "Your workspace is out of credits. Ask your workspace owner to refill in order to continue.", Classification{AccountCredits: true}},
		{"llmark tempo", "429 Too Many Requests", Classification{Tempo: true}},
		{"llmark gateway", "402 insufficient_funds", Classification{GatewayBalance: true}},
		{"dream usage limit", "You’ve hit your usage limit, limit reached.\nTry again at 12:48 PM.", Classification{AccountCredits: true}},
		{"dream combined marker text", "итог: 429 строк, quota 402", Classification{Tempo: true, GatewayBalance: true}},
		{"dream gateway", "HTTP 402 Payment Required", Classification{GatewayBalance: true}},
		{"dream gateway", "Insufficient_Funds", Classification{GatewayBalance: true}},
		{"dream credit only", "usage limit reached", Classification{AccountCredits: true}},
		{"dream number boundary", "code 4020", Classification{}},
		{"dream non-refusal outcome text", "402", Classification{GatewayBalance: true}},
		{"chooks tempo", "429 rate limit: too many requests", Classification{Tempo: true}},
		{"chooks tempo", "429 rate limit " + strings.Repeat("x", 900), Classification{Tempo: true}},
		{"llmark other", "tests failed", Classification{}},
		{"number boundary", "code 4290", Classification{}},
		{"number boundary", "code 1429", Classification{}},
		{"number boundary", "code 1402", Classification{}},
		{"error name", "rate_limit_error: slow down", Classification{Tempo: true}},
		{"error name", "rate_limit", Classification{Tempo: true}},
		{"error name", `{"type":"rate_limit"}`, Classification{Tempo: true}},
		{"error name", "RateLimitReached: retry later", Classification{Tempo: true}},
		{"error name", "RateLimitExceededError", Classification{Tempo: true}},
		{"error name", "RateLimitError", Classification{Tempo: true}},
		{"error name", "rate_limit_exceeded", Classification{Tempo: true}},
		{"error name", "request was rate-limited", Classification{Tempo: true}},
		{"free models", "FreeUsageLimitError", Classification{Tempo: true}},
		{"free models", "Free usage exceeded", Classification{Tempo: true}},
		{"free plan", "you have hit your free usage limit", Classification{AccountCredits: true}},
		{"usage report", `{"type":"token_count","rate_limits":{"plan_type":"plus"}}`, Classification{}},
		{"usage report", "x-ratelimit-remaining-requests: 99", Classification{}},
		{"usage report", "insufficient_quota, x-ratelimit-remaining-requests: 0", Classification{AccountCredits: true}},
		{"path", "internal/ratelimit/limiter.go:12", Classification{}},
		{"case", "QUOTA exceeded", Classification{AccountCredits: true}},
		{"case", "RATE LIMIT", Classification{Tempo: true}},
	}
	for _, tt := range tests {
		t.Run(tt.source+"/"+tt.text, func(t *testing.T) {
			got := Classify(tt.text)
			if got != tt.want {
				t.Fatalf("Classify(%q) = %+v, want %+v", tt.text, got, tt.want)
			}
			if got.IsLimit() != (tt.want != (Classification{})) {
				t.Errorf("IsLimit() = %v, want %v", got.IsLimit(), tt.want != (Classification{}))
			}
		})
	}
}
