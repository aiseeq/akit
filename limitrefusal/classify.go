// Package limitrefusal classifies provider refusal text without deciding what
// the caller should do next.
package limitrefusal

import "regexp"

var (
	// The name rate_limit alone is a refusal, while rate_limits and x-ratelimit-remaining are the usage report of an
	// accepted request, and ratelimit/ is a path.
	tempoPattern = regexp.MustCompile(`(?i)rate limit|rate[-_]?limit(?:ed|[-_]?error|[-_]?exceeded(?:error)?|[-_]?reached)?(?:[^\w/-]|$)|\b429\b|` +
		`too many requests|freeusagelimit|free usage exceeded`)
	accountCreditsPattern = regexp.MustCompile(`(?i)out of credits|usage limit|session limit|quota`)
	// A full disk is not a refusal of the provider.
	diskQuotaPattern      = regexp.MustCompile(`(?i)disk quota\b`)
	gatewayBalancePattern = regexp.MustCompile(`(?i)\b402\b|insufficient_funds`)
)

// Classification records the three independent refusal signals. A tempo
// refusal suppresses account-credit exhaustion even when both appear in text.
type Classification struct {
	Tempo          bool
	AccountCredits bool
	GatewayBalance bool
}

// Classify extracts refusal signals from provider error or output text.
func Classify(text string) Classification {
	tempo := tempoPattern.MatchString(text)
	return Classification{
		Tempo:          tempo,
		AccountCredits: !tempo && accountCreditsPattern.MatchString(diskQuotaPattern.ReplaceAllString(text, "disk")),
		GatewayBalance: gatewayBalancePattern.MatchString(text),
	}
}

// IsLimit reports whether any of the three limit signals is present.
func (c Classification) IsLimit() bool {
	return c.Tempo || c.AccountCredits || c.GatewayBalance
}
