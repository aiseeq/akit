package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"sort"
)

const gramEntryBytes = 15

// gramTable is the trigrams of numbered texts in an index file: a record of gramEntryBytes for each trigram, sorted
// by it — the trigram, the offset of its posting list from postingsAt and the length of the list — and the lists,
// sorted numbers of the texts. No list is empty, each begins where the one before it ends, the last ends with the file.
type gramTable struct {
	data       []byte // the whole file
	at         int
	count      int
	postingsAt int
}

func newGramTable(data []byte, at, count int) (gramTable, error) {
	if at > len(data) || count > (len(data)-at)/gramEntryBytes {
		return gramTable{}, fmt.Errorf("gram table is out of the file")
	}
	return gramTable{data: data, at: at, count: count, postingsAt: at + count*gramEntryBytes}, nil
}

// postings are the trigram of the i-th record and the bytes of its list, false when the list is not in its place.
func (t gramTable) postings(i int) ([3]byte, []byte, bool) {
	record := t.data[t.at+i*gramEntryBytes : t.at+(i+1)*gramEntryBytes]
	lists := t.data[t.postingsAt:]
	offset, count := binary.LittleEndian.Uint64(record[3:11]), uint64(binary.LittleEndian.Uint32(record[11:]))
	end := uint64(len(lists))
	if i+1 < t.count {
		end = binary.LittleEndian.Uint64(t.data[t.at+(i+1)*gramEntryBytes+3:])
	}
	if offset >= end || end > uint64(len(lists)) || end-offset != count*4 {
		return [3]byte(record), nil, false
	}
	return [3]byte(record), lists[offset:end], true
}

// find is the list of a trigram, empty when no text has it, and false when the file is broken.
func (t gramTable) find(gram [3]byte) ([]byte, bool) {
	i := sort.Search(t.count, func(i int) bool {
		at := t.at + i*gramEntryBytes
		return bytes.Compare(t.data[at:at+3], gram[:]) >= 0
	})
	if i == t.count {
		return nil, true
	}
	found, list, ok := t.postings(i)
	if found != gram {
		return nil, true
	}
	return list, ok
}

func (t gramTable) validate() error {
	var previous [3]byte
	for i := range t.count {
		gram, _, ok := t.postings(i)
		if !ok {
			return fmt.Errorf("gram posting is invalid")
		}
		if i > 0 && bytes.Compare(previous[:], gram[:]) >= 0 {
			return fmt.Errorf("gram table is unsorted")
		}
		previous = gram
	}
	return nil
}

// candidates are the sorted numbers of the texts that have all the trigrams of a word of the query. It is false when
// the table cannot tell them, and every text has to be read.
func (t gramTable) candidates(q query) ([]int, bool) {
	if !q.literalOnly {
		return nil, false
	}
	selected := make(map[int]struct{})
	for _, literal := range q.literals {
		if len(literal) < 3 {
			return nil, false
		}
		var lists [][]byte
		for gram := range textGrams(literal) {
			list, ok := t.find(gram)
			if !ok {
				return nil, false
			}
			lists = append(lists, list)
		}
		slices.SortFunc(lists, func(a, b []byte) int { return len(a) - len(b) })
		for shortest := lists[0]; len(shortest) > 0; shortest = shortest[4:] {
			id := binary.LittleEndian.Uint32(shortest)
			if inEvery(lists[1:], id) {
				selected[int(id)] = struct{}{}
			}
		}
	}
	return slices.Sorted(maps.Keys(selected)), true
}

// inEvery reports a number in all the sorted lists and drops the smaller numbers from them.
func inEvery(lists [][]byte, id uint32) bool {
	for i, list := range lists {
		for len(list) > 0 && binary.LittleEndian.Uint32(list) < id {
			list = list[4:]
		}
		lists[i] = list
		if len(list) == 0 || binary.LittleEndian.Uint32(list) != id {
			return false
		}
	}
	return true
}

func textGrams(folded string) map[[3]byte]struct{} {
	grams := make(map[[3]byte]struct{})
	for at := 0; at+3 <= len(folded); at++ {
		grams[[3]byte{folded[at], folded[at+1], folded[at+2]}] = struct{}{}
	}
	return grams
}

func sortedGrams[V any](postings map[[3]byte]V) [][3]byte {
	return slices.SortedFunc(maps.Keys(postings), func(a, b [3]byte) int { return bytes.Compare(a[:], b[:]) })
}

// appendGramTable writes the table of the sorted trigrams with the lists of postings.
func appendGramTable(out []byte, grams [][3]byte, postings func([3]byte) []byte) []byte {
	var lists []byte
	for _, gram := range grams {
		list := postings(gram)
		out = append(out, gram[:]...)
		out = binary.LittleEndian.AppendUint64(out, uint64(len(lists)))
		out = binary.LittleEndian.AppendUint32(out, uint32(len(list)/4))
		lists = append(lists, list...)
	}
	return append(out, lists...)
}

func postingList(ids map[uint32]struct{}) []byte {
	return appendPostings(nil, slices.Sorted(maps.Keys(ids)))
}

func appendPostings(list []byte, ids []uint32) []byte {
	for _, id := range ids {
		list = binary.LittleEndian.AppendUint32(list, id)
	}
	return list
}
