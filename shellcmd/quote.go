package shellcmd

import "strings"

// Quote returns word written so that a POSIX shell reads it back as one literal
// argument: as it is when it has only letters, digits and _-./:,+@%=, else in
// single quotes; an empty word is ”. A word such as X=1 is an argument only
// after a command name: before it the shell takes it for an assignment.
func Quote(word string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-./:,+@%=", r)
	}
	// zsh replaces =ls by the path of ls.
	if word != "" && word[0] != '=' && strings.TrimFunc(word, plain) == "" {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}
