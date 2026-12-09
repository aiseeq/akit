package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReviewR2ParallelHelper(t *testing.T) {
	root := os.Getenv("PRIOR_REVIEW_R2_ROOT")
	if root == "" {
		t.Skip("subprocess helper")
	}
	q, err := newQuery([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	files := []string{filepath.Join(root, "a.md"), filepath.Join(root, "b.md")}
	for range 20 {
		got := matchRunFilesCached(q, files)
		for i, r := range got {
			if r.err != nil || r.line != "needle "+filepath.Base(root)+" "+filepath.Base(files[i]) {
				t.Fatalf("incorrect result for %s: %+v", files[i], r)
			}
		}
	}
}

func TestReviewR2ParallelCompaction(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	base := t.TempDir()
	var children []*exec.Cmd
	var outputs [2]bytes.Buffer
	for i, name := range []string{"first", "second"} {
		root := filepath.Join(base, name)
		for _, file := range []string{"a.md", "b.md"} {
			write(t, filepath.Join(root, file), "needle "+name+" "+file+"\n")
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestReviewR2ParallelHelper$")
		cmd.Env = append(os.Environ(), "AKIT_PRIOR_CACHE_DIR="+cache, "PRIOR_REVIEW_R2_ROOT="+root)
		cmd.Stdout, cmd.Stderr = &outputs[i], &outputs[i]
		children = append(children, cmd)
	}
	for _, cmd := range children {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	for i, cmd := range children {
		if err := cmd.Wait(); err != nil {
			t.Errorf("child %d: %v\n%s", i, err, &outputs[i])
		}
	}
}

func TestReviewR2OrdinarySourceFreshness(t *testing.T) {
	for _, kind := range []string{"instruction", "fragment", "mechanism"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
			home := t.TempDir()
			var path string
			var search func() string
			if kind == "mechanism" {
				dir := filepath.Join(home, "mechanisms")
				path = filepath.Join(dir, "sample.md")
				q, err := newQuery([]string{"needle"})
				if err != nil {
					t.Fatal(err)
				}
				search = func() string {
					var out bytes.Buffer
					mechanisms(&out, q, paths{mechanisms: dir, inventory: filepath.Join(home, "absent")})
					return out.String()
				}
			} else {
				path = filepath.Join(home, "AGENTS.md")
				if kind == "fragment" {
					path = filepath.Join(home, ".claude", "codex", "frag", "skill", "sample.md")
				}
				search = func() string { return searchInstructions(t, home, "needle") }
			}
			write(t, path, "# before\n- rule before\n")
			if strings.Contains(search(), "rule needle") {
				t.Fatal("unexpected initial match")
			}
			write(t, path, "# title\n- rule needle\n")
			if got := search(); !strings.Contains(got, "rule needle") {
				t.Fatalf("edit missing: %s", got)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if got := search(); strings.Contains(got, "rule needle") {
				t.Fatalf("deleted source present: %s", got)
			}
			if kind == "mechanism" {
				data, err := os.ReadFile(cachePath(mechanismCacheName))
				if err != nil {
					t.Fatal(err)
				}
				var cache mechanismCache
				if err := json.Unmarshal(data, &cache); err != nil {
					t.Fatal(err)
				}
				if _, exists := cache.Files[path]; exists {
					t.Fatal("deleted mechanism remains in cache")
				}
			}
			write(t, path, "# title\n- rule needle again\n")
			if got := search(); !strings.Contains(got, "rule needle again") {
				t.Fatalf("added source missing: %s", got)
			}
		})
	}
}

func TestReviewR2DirectoryReplacedByFile(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	day := filepath.Join(root, "day")
	write(t, filepath.Join(day, "nested", "old.md"), "old\n")
	keep := filepath.Join(root, "keep.md")
	write(t, keep, "needle\n")
	if _, errs := runMarkdownFiles(root); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := os.RemoveAll(day); err != nil {
		t.Fatal(err)
	}
	write(t, day, "regular file\n")
	for range 2 {
		files, errs := runMarkdownFiles(root)
		if len(errs) != 0 || len(files) != 1 || files[0] != keep {
			t.Fatalf("after replacement files=%v errors=%v; want only %s", files, errs, keep)
		}
	}
}

func TestReviewR2RemovedRootReportsError(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := filepath.Join(t.TempDir(), "runs")
	write(t, filepath.Join(root, "a.md"), "needle\n")
	if _, errs := runMarkdownFiles(root); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if files, errs := runMarkdownFiles(root); len(errs) == 0 {
		t.Fatalf("missing root silently reported as files=%v", files)
	}
}

// Model a reader between two independent content and index renames.
func TestReviewR2ContentRenamedBeforeIndex(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	a, b := filepath.Join(root, "a.md"), filepath.Join(root, "b.md")
	write(t, a, "needle A\n")
	write(t, b, "needle B\n")
	runReports(t, root, "needle")
	index, err := loadRunIndex()
	if err != nil {
		t.Fatal(err)
	}
	index, err = mapRunIndexContents(index)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(index.content)
	first, okA := index.lookup(a)
	second, okB := index.lookup(b)
	if !okA || !okB {
		t.Fatal("missing cached entries")
	}
	entries := []runIndexEntry{second, first}
	if err := compactRunContents(entries, index); err != nil {
		t.Fatal(err)
	}
	got := runReports(t, root, "needle")
	if got[a].line != "needle A" || got[b].line != "needle B" {
		t.Fatalf("mixed content/index: a=%+v b=%+v", got[a], got[b])
	}
}

func TestReviewR2DeletedInstructionCacheEvicted(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	path := filepath.Join(home, "AGENTS.md")
	write(t, path, "needle\n")
	var notes []string
	q, err := newQuery([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	readInstructionDocs([]instructionFile{{path: path}}, home, q, &notes)
	if _, ok := loadInstructionCache().Files[path]; !ok {
		t.Fatal("fixture not cached")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	readInstructionDocs(nil, home, q, &notes)
	if _, ok := loadInstructionCache().Files[path]; ok {
		t.Fatal("deleted instruction still in persisted cache")
	}
}

func TestReviewR2InstructionIndexReadsOnlyCandidates(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	a, b := filepath.Join(home, "a.md"), filepath.Join(home, "b.md")
	write(t, a, "# needle\nneedle instruction\n")
	write(t, b, "# unrelated\nunrelated instruction\n")
	q, err := newQuery([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	readInstructionDocs([]instructionFile{{path: a}, {path: b}}, home, q, &notes)
	cache := loadInstructionCache()
	f, err := os.OpenFile(cachePath(instructionDataName), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0xff}, cache.Files[b].BlobAt); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	notes = nil
	docs := readInstructionDocs([]instructionFile{{path: a}, {path: b}}, home, q, &notes)
	if len(docs) != 1 || docs[0].path != "a.md" || len(notes) != 0 {
		t.Fatalf("unrelated cache record was read: docs=%v notes=%v", docs, notes)
	}
}

func TestReviewR2InstructionIndexRefreshesSameSizePreservedMtime(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	path := filepath.Join(home, "AGENTS.md")
	write(t, path, "needle content\n")
	file := instructionFile{path: path}
	var notes []string
	before, err := newQuery([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	if docs := readInstructionDocs([]instructionFile{file}, home, before, &notes); len(docs) != 1 {
		t.Fatalf("initial instruction missing: %v", notes)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, "absent content\n")
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := newQuery([]string{"absent"})
	if err != nil {
		t.Fatal(err)
	}
	notes = nil
	if docs := readInstructionDocs([]instructionFile{file}, home, after, &notes); len(docs) != 1 || len(notes) != 0 {
		t.Fatalf("same-size instruction edit was missed: docs=%v notes=%v", docs, notes)
	}
}

func TestReviewR3InstructionIndexReusesUnchangedBlobs(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	a, b := filepath.Join(home, "a.md"), filepath.Join(home, "b.md")
	write(t, a, "first needle\n")
	write(t, b, "stable unrelated\n")
	files := []instructionFile{{path: a}, {path: b}}
	q, err := newQuery([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	readInstructionDocs(files, home, q, &notes)
	before := loadInstructionCache()
	write(t, a, "first changed!\n")
	q, err = newQuery([]string{"changed"})
	if err != nil {
		t.Fatal(err)
	}
	readInstructionDocs(files, home, q, &notes)
	after := loadInstructionCache()
	if after.Generation != before.Generation+1 {
		t.Fatalf("index generation = %d, want %d", after.Generation, before.Generation+1)
	}
	if after.Files[b].BlobAt != before.Files[b].BlobAt || after.Files[b].BlobSize != before.Files[b].BlobSize {
		t.Fatalf("unchanged instruction blob moved: before=%+v after=%+v", before.Files[b], after.Files[b])
	}
	if after.Files[a].BlobAt < before.Files[a].BlobAt+before.Files[a].BlobSize {
		t.Fatalf("changed instruction was not appended: before=%+v after=%+v", before.Files[a], after.Files[a])
	}
}

func TestReviewR3WarmInstructionIndexUsesEmbeddedMetadata(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	path := filepath.Join(home, "AGENTS.md")
	write(t, path, "warm metadata needle\n")
	file := instructionFile{path: path}
	q, err := newQuery([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	if docs := readInstructionDocs([]instructionFile{file}, home, q, &notes); len(docs) != 1 {
		t.Fatalf("initial instruction missing: %v", notes)
	}
	index, err := loadInstructionIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer index.close()
	if len(index.paths) != 1 || index.paths[0] != path || len(index.files) != 1 || index.files[0].Size == 0 || index.files[0].BlobSize == 0 {
		t.Fatalf("instruction metadata missing from binary index: paths=%v files=%+v", index.paths, index.files)
	}
	if err := os.Remove(cachePath(instructionCacheName)); err != nil {
		t.Fatal(err)
	}
	notes = nil
	if docs := readInstructionDocs([]instructionFile{file}, home, q, &notes); len(docs) != 1 || len(notes) != 0 {
		t.Fatalf("warm index depended on JSON metadata cache: docs=%v notes=%v", docs, notes)
	}
}

func TestReviewR3FragmentDuplicateUsesNormalizedIndex(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	ordinary := filepath.Join(home, ".claude", "CLAUDE.md")
	fragment := filepath.Join(home, ".claude", "codex", "frag", "one.md")
	write(t, ordinary, "- Run `wfor`   now please when waiting.\n")
	write(t, fragment, "- Run wfor now please when waiting.\n")
	q, err := newQuery([]string{"wfor now"})
	if err != nil {
		t.Fatal(err)
	}
	roots, _ := instructionRoots(home)
	files, _ := instructionFiles(roots)
	var notes []string
	readInstructionDocs(files, home, q, &notes)
	index, err := loadInstructionIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer index.close()
	candidates := instructionCandidates(q, index)
	if !candidates[ordinary] || !candidates[fragment] {
		t.Fatalf("normalized index omitted duplicate candidates: %v", candidates)
	}
	got := searchInstructions(t, home, "wfor now")
	if strings.Contains(got, "codex/frag/one.md") {
		t.Fatalf("normalized duplicate fragment was printed:\n%s", got)
	}
}

func TestReviewR3ShortLiteralUsesAllIndexCandidates(t *testing.T) {
	q, err := newQuery([]string{"ba"})
	if err != nil {
		t.Fatal(err)
	}
	idx := instructionIndex{paths: []string{"a.md", "b.md"}}
	if got := instructionCandidates(q, idx); !got["a.md"] || !got["b.md"] {
		t.Fatalf("short instruction literal omitted candidates: %v", got)
	}
	if ids, ok := (replyIndex{blocks: []replyBlockOffset{{}, {}}}).candidateBlocks(q); ok || ids != nil {
		t.Fatalf("short reply literal should request full scan: ids=%v indexed=%v", ids, ok)
	}
}

func TestReviewR3ReplyCandidatesIntersectMappedPostings(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	path := filepath.Join(t.TempDir(), "user-replies.md")
	write(t, path, "### first\nalpha beta\n\n### second\nalpha only\n\n### third\nbeta alpha\n")
	source, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	index, _, err := writeReplyIndex(data, info)
	if err != nil {
		t.Fatal(err)
	}
	defer index.close()
	q, err := newQuery([]string{"alpha beta"})
	if err != nil {
		t.Fatal(err)
	}
	ids, indexed := index.candidateBlocks(q)
	if !indexed || !reflect.DeepEqual(ids, []int{0}) {
		t.Fatalf("mapped posting intersection = %v, indexed=%t; want [0]", ids, indexed)
	}
}

func TestReviewR2ReplyIndexPartialSelectionAndRefresh(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	path := filepath.Join(t.TempDir(), "user-replies.md")
	first := "### 2026-12-01T00:00:00Z · claude 01234567\nв ответ на: needle context\nneedle answer\n\n"
	second := "### 2026-12-02T00:00:00Z · claude 89abcdef\nв ответ на: absent context\nother answer\n"
	write(t, path, first+second)
	q, err := newQuery([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	want := replyBlocks(first+second, q)
	got, _, err := indexedReplyBlocks(path, q)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("indexed reply selection differs: got=%v want=%v err=%v", got, want, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, string(data)+"\n### 2026-12-03T00:00:00Z · claude fedcba98\nв ответ на: needle again\nneedle newest\n")
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want = replyBlocks(string(data), q)
	got, _, err = indexedReplyBlocks(path, q)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("stale reply index used after append: got=%v want=%v err=%v", got, want, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), "absent context", "needle context", 1)
	if updated == string(data) {
		t.Fatal("same-size fixture not found")
	}
	write(t, path, updated)
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	want = replyBlocks(updated, q)
	got, _, err = indexedReplyBlocks(path, q)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("same-size source update with restored mtime was missed: got=%v want=%v err=%v", got, want, err)
	}
}

func TestReplyIndexAppendDetectsEditNearPreviousEnd(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	path := filepath.Join(t.TempDir(), "user-replies.md")
	initial := "### first\n" + strings.Repeat("padding line\n", 6000) + "marmot near end\n"
	write(t, path, initial)
	if _, _, err := indexedReplyBlocks(path, mustQuery(t, "marmot")); err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(initial, "marmot", "badger", 1) + "\n### appended\nnew note\n"
	write(t, path, updated)
	q := mustQuery(t, "badger")
	want := replyBlocks(updated, q)
	got, _, err := indexedReplyBlocks(path, q)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("near-end edit plus append = %v, want %v, err=%v", got, want, err)
	}
}

func TestReplyIndexAppendRebuildsAfterFullIndexExpires(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	path := filepath.Join(t.TempDir(), "user-replies.md")
	initial := "### first\nmarmot at the beginning\n" + strings.Repeat("padding line\n", 7000) + "\n### tail\nunchanged tail\n"
	write(t, path, initial)
	if _, _, err := indexedReplyBlocks(path, mustQuery(t, "marmot")); err != nil {
		t.Fatal(err)
	}
	indexFile, err := os.OpenFile(cachePath(replyIndexName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var builtAt [8]byte
	binary.LittleEndian.PutUint64(builtAt[:], uint64(time.Now().Add(-25*time.Hour).UnixNano()))
	if _, err := indexFile.WriteAt(builtAt[:], 60); err != nil {
		t.Fatal(err)
	}
	if err := indexFile.Close(); err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(initial, "marmot", "badger", 1) + "\n### appended\nnew note\n"
	write(t, path, updated)
	q := mustQuery(t, "badger")
	want := replyBlocks(updated, q)
	got, _, err := indexedReplyBlocks(path, q)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("expired middle edit plus append = %v, want %v, err=%v", got, want, err)
	}
}

func TestReplyIndexAppendRebuildsAfterVersionChange(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	path := filepath.Join(t.TempDir(), "user-replies.md")
	initial := "### first\nold phrase remains searchable\n"
	write(t, path, initial)
	if _, _, err := indexedReplyBlocks(path, mustQuery(t, "old phrase")); err != nil {
		t.Fatal(err)
	}

	indexPath := cachePath(replyIndexName)
	indexFile, err := os.OpenFile(indexPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	previousBuiltAt := time.Now().Add(-time.Hour).UnixNano()
	var oldVersion [4]byte
	binary.LittleEndian.PutUint32(oldVersion[:], replyIndexVersion-1)
	var builtAt [8]byte
	binary.LittleEndian.PutUint64(builtAt[:], uint64(previousBuiltAt))
	if _, err := indexFile.WriteAt(oldVersion[:], 8); err != nil {
		t.Fatal(err)
	}
	if _, err := indexFile.WriteAt(builtAt[:], 60); err != nil {
		t.Fatal(err)
	}
	if err := indexFile.Close(); err != nil {
		t.Fatal(err)
	}

	updated := initial + "\n### appended\nnewcomer phrase appears here\n"
	write(t, path, updated)
	q := mustQuery(t, "newcomer phrase")
	got, _, err := indexedReplyBlocks(path, q)
	want := replyBlocks(updated, q)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("query after appending to an older-version index = %v, want %v, err=%v", got, want, err)
	}

	indexData, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if version := binary.LittleEndian.Uint32(indexData[8:12]); version != replyIndexVersion {
		t.Fatalf("reply index version after query = %d, want %d", version, replyIndexVersion)
	}
	if rebuiltAt := int64(binary.LittleEndian.Uint64(indexData[60:68])); rebuiltAt <= previousBuiltAt {
		t.Fatalf("reply index full-build time after query = %d, want later than %d", rebuiltAt, previousBuiltAt)
	}
}

func mustQuery(t *testing.T, text string) query {
	t.Helper()
	q, err := newQuery([]string{text})
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// A rebuild caused by a matching report should not inspect unrelated contents.
func TestReviewR2RebuildAvoidsUnmatchedContents(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	a := filepath.Join(root, "a.md")
	b := filepath.Join(root, "b.md")
	write(t, a, "needle 1\n")
	write(t, b, "unrelated\n")
	runReports(t, root, "needle")
	index, err := loadRunIndex()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := index.lookup(b)
	if !ok {
		t.Fatal("missing unrelated report")
	}
	f, err := os.OpenFile(cachePath(runContentName), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte{0}, entry.ContentAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	write(t, a, "needle 2\n")
	runReports(t, root, "needle")
	index, err = loadRunIndex()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := index.lookup(b); !ok {
		t.Fatal("rebuild inspected and discarded unrelated gzip")
	}
}

func TestReviewR2BloomRejectionSkipsMappedContents(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "unrelated.md")
	write(t, path, "unrelated words only\n")
	runReports(t, root, "needle")
	reads := 0
	runEntryReadHook = func(string) { reads++ }
	t.Cleanup(func() { runEntryReadHook = nil })
	runReports(t, root, "needle")
	if reads != 0 {
		t.Fatalf("Bloom-rejected report read from mmap %d times", reads)
	}
}
