package main

import (
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func TestGramTableCandidates(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	words := []string{"abc", "abcd", "bcd", "ключ", "лючи", "zzzz", "cab"}
	var texts []string
	postings := make(map[[3]byte]map[uint32]struct{})
	for id := range uint32(200) {
		var b strings.Builder
		for range rng.IntN(5) {
			b.WriteString(words[rng.IntN(len(words)-1)])
			b.WriteString([]string{"", " "}[rng.IntN(2)])
		}
		texts = append(texts, b.String())
		for gram := range textGrams(b.String()) {
			if postings[gram] == nil {
				postings[gram] = make(map[uint32]struct{})
			}
			postings[gram][id] = struct{}{}
		}
	}
	grams := sortedGrams(postings)
	data := appendGramTable([]byte("header"), grams, func(gram [3]byte) []byte { return postingList(postings[gram]) })
	table, err := newGramTable(data, len("header"), len(grams))
	if err != nil {
		t.Fatal(err)
	}
	if err := table.validate(); err != nil {
		t.Fatal(err)
	}
	for _, query := range [][]string{{"abcd"}, {"ключи"}, {"abc", "лючи"}, {"zzzz"}, {"zzzz", "cab"}, {"abcabc"}} {
		q, err := newQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		var want []int
		for id, text := range texts {
			for _, word := range query {
				all := true
				for gram := range textGrams(word) {
					all = all && strings.Contains(text, string(gram[:]))
				}
				if all {
					want = append(want, id)
					break
				}
			}
		}
		if got, ok := table.candidates(q); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, %v, want %v", query, got, ok, want)
		}
	}
	for _, query := range []string{"ab", "ab.d"} {
		if got, ok := table.candidates(mustQuery(t, query)); ok {
			t.Errorf("%q: the table cannot tell its candidates, got %v", query, got)
		}
	}
}

func TestGramTableValidate(t *testing.T) {
	table := func(count byte, grams ...string) gramTable {
		var sorted [][3]byte
		for _, gram := range grams {
			sorted = append(sorted, [3]byte([]byte(gram)))
		}
		data := appendGramTable(nil, sorted, func([3]byte) []byte { return postingList(map[uint32]struct{}{1: {}}) })
		data[gramEntryBytes-4] = count // the length of the first list
		table, err := newGramTable(data, 0, len(grams))
		if err != nil {
			t.Fatal(err)
		}
		return table
	}
	if err := table(1, "abc", "abd").validate(); err != nil {
		t.Errorf("a sound table: %v", err)
	}
	if table(9, "abc", "abd").validate() == nil {
		t.Error("a list out of the file is valid")
	}
	if table(0, "abc", "abd").validate() == nil {
		t.Error("an empty list is valid")
	}
	if table(2, "abc", "abd").validate() == nil {
		t.Error("a list that runs into the next one is valid")
	}
	if table(1, "abd", "abc").validate() == nil {
		t.Error("an unsorted table is valid")
	}
}

// The probes are plain flock calls: a prior of an earlier version locks the same file with them.
func TestLockCacheIsExclusive(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	unlock, err := lockCache("test.lock")
	if err != nil {
		t.Fatal(err)
	}
	other, err := os.Open(cachePath("test.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("a second reader of a locked cache: %v", err)
	}
	unlock()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the lock is held after unlock: %v", err)
	}
}

// A list of a wrong length hides no replies: they are read whole, as the instructions are when their index is broken.
func TestReplyIndexWithABrokenListReadsTheJournal(t *testing.T) {
	for name, length := range map[string]uint32{"out of the file": 0xff000001, "empty": 0, "cut": 1} {
		t.Run(name, func(t *testing.T) { testReplyIndexWithAList(t, length) })
	}
}

func testReplyIndexWithAList(t *testing.T, length uint32) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	path := filepath.Join(t.TempDir(), "user-replies.md")
	text := "### first\nold needle\n\n### second\nnew needle\n"
	write(t, path, text)
	q := mustQuery(t, "needle")
	if _, _, err := indexedReplyBlocks(path, q); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cachePath(replyIndexName))
	if err != nil {
		t.Fatal(err)
	}
	index, _, err := readReplyIndexHeader(data)
	if err != nil {
		t.Fatal(err)
	}
	for i := range index.grams.count {
		at := index.grams.at + i*gramEntryBytes
		if string(data[at:at+3]) == "nee" {
			binary.LittleEndian.PutUint32(data[at+11:], length)
		}
	}
	if err := os.WriteFile(cachePath(replyIndexName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	got, _, err := indexedReplyBlocks(path, q)
	if want := replyBlocks(text, q); err != nil || len(want) != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v, want %v", got, err, want)
	}
}
