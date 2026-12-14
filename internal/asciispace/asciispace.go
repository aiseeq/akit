// Package asciispace provides the ASCII whitespace set used by HTML and regular expressions.
package asciispace

// IsSpace reports whether b is one of the five ASCII whitespace bytes.
func IsSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}
