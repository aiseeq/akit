// Package secretmaskfuzz holds the fuzz test of secretmask apart from its other tests: go test opens the corpus of a fuzz
// test by its path, and then never finds the results of the package in the cache in another copy of the tree.
package secretmaskfuzz

import (
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/secretmask"
)

// FuzzMaskCommand: names and signs in any order hide something or nothing, and never break the line.
func FuzzMaskCommand(f *testing.F) {
	const marker = "[скрыто:"
	if masked := secretmask.MaskCommand("tool --password=Zq7xW9vK2mPq8Rt"); !strings.Contains(masked, marker) {
		f.Fatalf("the mark of a hidden value is not %q: %q", marker, masked)
	}
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	words := []string{"token", "reset-token", "api-key", "auth", "author", "authored-by", "password", "secret", "bearer", "basic",
		"qwe", " ", " ", "=", ":", `"`, "'", `\`, "-", "--", "_", "|", ")", marker, "]", "я"}
	f.Fuzz(func(t *testing.T, picks []byte) {
		if len(picks) > 64 {
			t.Skip("a long line takes the time of many short ones")
		}
		var line strings.Builder
		for _, pick := range picks {
			line.WriteString(words[int(pick)%len(words)])
		}
		secretmask.MaskCommand(line.String())
	})
}
