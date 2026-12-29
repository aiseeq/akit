package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestSamplePoolGivesBackWhatItTook(t *testing.T) {
	dir := t.TempDir()
	p := samplePool{dir: dir}
	want := []example{
		{kind: "k", ref: "a:1", agent: "x", command: "line\n\"q\"\tю", output: strings.Repeat("o", 1<<20), day: "2026-01-02"},
		{kind: "empty"},
	}
	var refs []sampleRef
	for i := range want {
		refs = append(refs, p.add(&want[i]))
	}
	for i := range refs {
		if got, err := p.get(refs[i]); err != nil || got != want[i] {
			t.Errorf("sample %d: %.200v, %v", i, got, err)
		}
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("files left: %v, %v", left, err)
	}
}

func TestSamplePoolFailureFailsTheReport(t *testing.T) {
	u := newRun(time.Unix(0, 0), time.Unix(1, 0), 1, t.TempDir(), "")
	u.pool.dir = "/nonexistent"
	u.waitSamples = append(u.waitSamples, u.pool.add(&example{kind: "habit-wait"}))
	if err := u.writeExamples(); err == nil {
		t.Fatal("no error")
	}
}

func TestModelAtLine(t *testing.T) {
	u := &run{}
	changes := []modelChange{{3, "a"}, {7, "b"}}
	for line, want := range map[int]string{0: "unknown", 2: "unknown", 3: "a", 6: "a", 7: "b", 99: "b"} {
		if got := u.modelAt(changes, line); got != want {
			t.Errorf("line %d: %s, want %s", line, got, want)
		}
	}
}
