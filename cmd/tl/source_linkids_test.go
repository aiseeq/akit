package main

import (
	"strings"
	"testing"
)

func TestSourceLinkIDUsesPathWhenIDIsPrefix(t *testing.T) {
	t.Parallel()
	paths := []string{"/home/project/session/subagents/agent-abc.jsonl", "/home/project/session/subagents/agent-abcd.jsonl"}
	sources := []source{{Path: paths[0], ID: "abc"}}
	got := sourceLinkIDs(sources, sources, paths, "/home", nil)[paths[0]]
	if strings.HasPrefix(got, "abc") {
		t.Fatalf("ambiguous short id %q; want path link", got)
	}
}

func TestSourceLinkIDAvoidsLiveNamePrefix(t *testing.T) {
	t.Parallel()
	path := "/home/project/01a20453-0000-4000-8000-000000000001.jsonl"
	sources := []source{{Path: path, ID: path}}
	got := sourceLinkIDs(sources, sources, []string{path}, "/home", map[string]bool{"01a20453": true})[path]
	if got == "01a20453" {
		t.Fatalf("link id %q collides with a live name", got)
	}
	// a session named by the whole id leaves no part of it for the link
	const id = "01a20453-0000-4000-8000-000000000001"
	live := map[string]bool{}
	for n := linkLength; n <= len(id); n++ {
		live[id[:n]] = true
	}
	if got := sourceLinkIDs(sources, sources, []string{path}, "/home", live)[path]; got != "~/project/"+id+".jsonl" {
		t.Fatalf("link id %q, want the path", got)
	}
}
