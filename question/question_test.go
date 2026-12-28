package question

import (
	"slices"
	"testing"
)

func TestIn(t *testing.T) {
	text := "Delete the old cache? It is 2 GB.\n\n```\nwhy?\n```\n\nSee https://example.com/?a=1 and `x?`.\n\n" +
		"**Keep the index?** Delete the old cache?\n\nI wait for the answer."
	want := []string{"Delete the old cache?", "Keep the index?"}
	if got := In(text); !slices.Equal(got, want) {
		t.Errorf("In = %q, want %q", got, want)
	}
	if got := InLastParagraph(text); len(got) != 0 {
		t.Errorf("InLastParagraph = %q, want none", got)
	}
	if got := InLastParagraph("Done.\n\nKeep it?"); !slices.Equal(got, []string{"Keep it?"}) {
		t.Errorf("InLastParagraph = %q", got)
	}
	if In("") != nil || InLastParagraph("") != nil {
		t.Error("a question found in an empty message")
	}
}

func TestLastParagraphSkipsIndentedListFence(t *testing.T) {
	text := "- example:\n  ```\n  Hidden question?\n  ```"
	if got := plainParagraphs(text); !slices.Equal(got, []string{"- example:"}) {
		t.Fatalf("plainParagraphs() = %q, want the list paragraph alone", got)
	}
}
