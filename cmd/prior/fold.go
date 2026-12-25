package main

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/internal/needles"
)

var bmpFold = buildBMPFold()

func buildBMPFold() [1 << 16]rune {
	var table [1 << 16]rune
	for r := range table {
		table[r] = needles.Fold(rune(r))
	}
	return table
}

// foldRuneFast is needles.Fold by a table.
func foldRuneFast(r rune) rune {
	if r >= 0 && r <= 0xFFFF {
		return bmpFold[r]
	}
	return needles.Fold(r)
}

// foldText folds a text rune by rune. The caches keep the trigrams of folded texts: a change of the fold needs new
// versions of them (instructionCacheVersion, replyIndexVersion).
func foldText(text string) string {
	var folded strings.Builder
	folded.Grow(len(text))
	for i, r := range text {
		if r < utf8.RuneSelf {
			b := text[i]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			folded.WriteByte(b)
			continue
		}
		r = foldRuneFast(r)
		var encoded [utf8.UTFMax]byte
		n := utf8.EncodeRune(encoded[:], r)
		_, _ = folded.Write(encoded[:n])
	}
	return folded.String()
}

// appendFold appends foldText(string(src)) to dst without building an intermediate string.
func appendFold(dst, src []byte) []byte {
	for i := 0; i < len(src); {
		b := src[i]
		if b < utf8.RuneSelf {
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			dst = append(dst, b)
			i++
			continue
		}
		// Two-byte sequences (Cyrillic, Greek, Latin supplements) are decoded inline: they dominate non-ASCII text.
		if b >= 0xC2 && b < 0xE0 && i+1 < len(src) && src[i+1]&0xC0 == 0x80 {
			r := bmpFold[rune(b&0x1F)<<6|rune(src[i+1]&0x3F)]
			if r >= 0x80 && r < 0x800 {
				dst = append(dst, 0xC0|byte(r>>6), 0x80|byte(r&0x3F))
			} else {
				dst = utf8.AppendRune(dst, r)
			}
			i += 2
			continue
		}
		r, n := utf8.DecodeRune(src[i:])
		dst = utf8.AppendRune(dst, foldRuneFast(r))
		i += n
	}
	return dst
}

// mayMatch reports a text that holds one of every group of required texts, by has.
func mayMatch(required [][]string, has func(text string) bool) bool {
	return !slices.ContainsFunc(required, func(group []string) bool { return !slices.ContainsFunc(group, has) })
}

// matchFiltered rejects only strings that cannot match the regexp. The regexp remains
// authoritative for every candidate, including expressions without required texts.
func matchFiltered(re *regexp.Regexp, required [][]string, text string) bool {
	return matchFilteredFolded(re, required, text, foldText(text))
}

func matchFilteredFolded(re *regexp.Regexp, required [][]string, text, folded string) bool {
	return mayMatch(required, func(needle string) bool { return strings.Contains(folded, needle) }) && re.MatchString(text)
}
