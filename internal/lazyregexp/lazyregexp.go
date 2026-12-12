// Package lazyregexp provides a concurrency-safe lazily compiled regular expression.
package lazyregexp

import (
	"regexp"
	"sync"
)

// Regexp compiles its pattern on the first operation that uses it.
type Regexp struct {
	get func() *regexp.Regexp
}

// New returns a regular expression that is compiled on first use.
func New(pattern string) *Regexp {
	return &Regexp{get: sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(pattern) })}
}

func (r *Regexp) Get() *regexp.Regexp { return r.get() }

func (r *Regexp) FindAllStringIndex(s string, n int) [][]int {
	return r.get().FindAllStringIndex(s, n)
}
func (r *Regexp) FindAllStringSubmatchIndex(s string, n int) [][]int {
	return r.get().FindAllStringSubmatchIndex(s, n)
}
func (r *Regexp) FindAllStringSubmatch(s string, n int) [][]string {
	return r.get().FindAllStringSubmatch(s, n)
}
func (r *Regexp) FindStringIndex(s string) []int       { return r.get().FindStringIndex(s) }
func (r *Regexp) FindStringSubmatch(s string) []string { return r.get().FindStringSubmatch(s) }
func (r *Regexp) FindStringSubmatchIndex(s string) []int {
	return r.get().FindStringSubmatchIndex(s)
}
func (r *Regexp) MatchString(s string) bool { return r.get().MatchString(s) }
func (r *Regexp) ReplaceAllString(s, repl string) string {
	return r.get().ReplaceAllString(s, repl)
}
func (r *Regexp) ReplaceAllStringFunc(s string, f func(string) string) string {
	return r.get().ReplaceAllStringFunc(s, f)
}
