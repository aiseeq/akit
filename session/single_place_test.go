package session

import (
	"path/filepath"
	"testing"
)

func TestProjectPathForFolder(t *testing.T) {
	want := filepath.Join("/home/person", "git", "sample")
	if got, ok := ProjectPathForFolder(ProjectFolder(want), "/tmp/elsewhere", want); !ok || got != want {
		t.Fatalf("ProjectPathForFolder = (%q,%v)", got, ok)
	}
}

func TestScratchpadCandidatesFromPaths(t *testing.T) {
	id := "01234567-89ab-cdef-0123-456789abcdef"
	paths := []string{"/projects/-home-person-git-one/" + id + ".jsonl", "/projects/-home-person-work-two/" + id + ".jsonl"}
	got := ScratchpadCandidates(paths)
	candidates := got[ScratchpadNumber(id)]
	if len(candidates) != 2 || candidates[0].Project != "-home-person-git-one" || candidates[1].Project != "-home-person-work-two" {
		t.Fatalf("candidates = %+v", candidates)
	}
}
