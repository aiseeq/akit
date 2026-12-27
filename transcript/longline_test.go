package transcript

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func longLimit(t *testing.T, n int) {
	t.Helper()
	was := maxLine
	maxLine = n
	t.Cleanup(func() { maxLine = was })
}

func userLine(text, picture string) string {
	return `{"type":"user","timestamp":"2026-10-25T10:00:00.000Z","message":{"role":"user","content":[{"type":"text","text":"` + text +
		`"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + picture + `"}}]}}`
}

// The line comes the same however it is split into parts: the runs and the notes do not depend on the reads.
func TestLineCutterParts(t *testing.T) {
	picture := strings.Repeat("iVBOR+/0", cutRun/8)
	for _, tc := range []struct{ name, line, want string }{
		{"a run as long as the limit is cut", userLine("look", picture), userLine("look", "[cut 4096 bytes]")},
		{"a shorter one stays", userLine("look", picture[1:]), userLine("look", picture[1:])},
		{"two, one with an escape inside", userLine("a", picture+`\/`+picture+"="), userLine("a", `[cut 4096 bytes]\/[cut 4097 bytes]`)},
		{"an escape of a letter before it", userLine("a", `\n`+picture), userLine("a", `\n[cut 4096 bytes]`)},
		{"an escape of a code before it", userLine("a", `\\\u00e9`+picture), userLine("a", `\\\u00e9[cut 4096 bytes]`)},
		{"at the end of the line", picture, "[cut 4096 bytes]"},
	} {
		for _, n := range []int{1, 7, 4095, 4096, 4097, 1 << 20} {
			c := NewLineCutter(1 << 20)
			for rest := []byte(tc.line); len(rest) > 0; {
				part := rest[:min(n, len(rest))]
				c.Add(part)
				rest = rest[len(part):]
			}
			if got := string(c.Line()); got != tc.want {
				t.Errorf("%s, parts of %d: %.300q, want %.300q", tc.name, n, got, tc.want)
			}
		}
	}
}

func TestLineCutterTooLongWithoutFiles(t *testing.T) {
	line := userLine(strings.Repeat("a word ", 1000), "x")
	c := NewLineCutter(5000)
	c.Add([]byte(line))
	var got struct {
		Type  string
		Bytes int
	}
	if err := json.Unmarshal(c.Line(), &got); err != nil || got.Type != "cut-line" || got.Bytes != len(line) {
		t.Fatalf("%q (%v), want a record of %d bytes", c.Line(), err, len(line))
	}
}

// A run that is still going counts for nothing at the limit: it may be cut, and the split must not decide.
func TestLineCutterAtTheLimit(t *testing.T) {
	line := userLine(strings.Repeat("a word ", 650), strings.Repeat("iVBOR+/0", cutRun/8))
	for _, n := range []int{1, 1000, 1 << 20} {
		c := NewLineCutter(5000)
		for rest := []byte(line); len(rest) > 0; {
			part := rest[:min(n, len(rest))]
			c.Add(part)
			rest = rest[len(part):]
		}
		if got := string(c.Line()); !strings.Contains(got, "[cut 4096 bytes]") {
			t.Errorf("parts of %d: %.80q", n, got)
		}
	}
}

// A line past the limit takes nothing from the lines beside it and is not a bad one.
func TestReadLongLine(t *testing.T) {
	longLimit(t, 5000)
	picture := strings.Repeat("iVBOR+/0", 1000)
	for _, tc := range []struct{ name, long, want string }{
		{"with a picture", userLine("look here", picture), "1 before|2 look here|3 after"},
		{"of text alone", userLine(strings.Repeat("a word ", 1000), "x"), "1 before|3 after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			data := userLine("before", "x") + "\n" + tc.long + "\n" + userLine("after", "x") + "\n"
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			for name, keep := range map[string]func([]byte) bool{"all": nil, "filtered": WithoutResults} {
				var got []string
				meta, err := Read(path, keep, func(e Event) {
					text, _, _ := strings.Cut(e.Text, "\n")
					got = append(got, string(rune('0'+e.Line))+" "+strings.TrimSpace(strings.ReplaceAll(text, "[Image]", "")))
				})
				if err != nil || meta.Bad != 0 {
					t.Fatalf("%s: %v, %d bad lines (%v)", name, err, meta.Bad, meta.FirstBad)
				}
				if s := strings.Join(got, "|"); s != tc.want {
					t.Errorf("%s: %q, want %q", name, s, tc.want)
				}
			}
		})
	}
}

func TestFollowRefusesLongLine(t *testing.T) {
	longLimit(t, 100)
	if err := NewFollow().Feed(append(bytes.Repeat([]byte("a"), 101), '\n'), func(Event) {}); err == nil {
		t.Fatal("a line past the limit was taken whole")
	}
}
