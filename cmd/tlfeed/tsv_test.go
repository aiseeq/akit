package main

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/price"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestEventRowKeepsClaudePriceFields(t *testing.T) {
	t.Parallel()
	restore, err := price.SetTableForTest("# checked: test\n" +
		"claude-test-opus\tbase\t4\t5\t8\t0.20\t20\n" +
		"claude-test-opus\tfast\t8\t10\t16\t0.40\t40\n")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	const raw = `{"input_tokens":7,"output_tokens":90,"cache_read_input_tokens":0,"cache_creation_input_tokens":5000,"speed":"fast","inference_geo":"us","cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":5000}}`
	u, err := transcript.ParseUsage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	eventRow(&b, &file{src: transcript.Source{ID: "agent", ParentID: "session"}, kind: "sub"}, &transcript.Event{
		Line: 1, Role: transcript.Agent, Reply: &transcript.Reply{ID: "reply", RequestID: "request", Model: "claude-test-opus", Usage: u},
	}, 7)
	fields := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\t")
	if want := strings.Count(eventColumns, ",") + 1; len(fields) != want {
		t.Fatalf("event row has %d columns, want %d: %q", len(fields), want, b.String())
	}
	if fields[6] != "7" {
		t.Fatalf("event sequence = %q, want 7", fields[6])
	}
	if fields[2] != "agent" {
		t.Fatalf("subagent event session = %q, want source session", fields[2])
	}
	if fields[25] != "session" {
		t.Fatalf("subagent usage session = %q, want parent session", fields[25])
	}
	fromUsage := price.Usage{Input: 7, Output: 90, CacheRead: 0, CacheWrite: 5000, Write5m: 0, Write1h: 5000, Fast: true, Geo: "us"}
	fromRaw, err := transcript.ParseUsage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	fromColumns := price.Usage{Input: 7, Output: 90, CacheWrite: 5000, Write1h: 5000, Fast: true, Geo: "us"}
	got, ok := price.Cost("claude-test-opus", fromColumns)
	want, rawOK := price.Cost("claude-test-opus", *fromRaw)
	if !ok || !rawOK || got != want || fromUsage != *fromRaw {
		t.Fatalf("usage row price %.9f (ok %v), raw price %.9f (ok %v), columns %+v raw %+v", got, ok, want, rawOK, fromColumns, fromRaw)
	}
	if fields[20] != "0" || fields[21] != "5000" || fields[22] != "true" || fields[23] != "us" {
		t.Fatalf("price fields were not written to event row: %q", b.String())
	}
}

func TestEventRowCodexUsesFullRolloutAndSkipsMissingUsage(t *testing.T) {
	t.Parallel()
	var rows []string
	for _, name := range []string{"rollout-2026-11-25T10-00-00-0199abcd-1111-7000-8000-000000000001.jsonl", "rollout-2026-11-25T10-00-00-0199abcd-2222-7000-8000-000000000002.jsonl"} {
		var b bytes.Buffer
		eventRow(&b, &file{kind: "codex", src: transcript.Source{ID: "0199abcd", Path: "/synthetic/" + name}}, &transcript.Event{
			Line: 12, Tokens: &transcript.Tokens{Model: "gpt-test-model", Last: &transcript.TokenUsage{Input: 10, CachedInput: 4, Output: 3}},
		}, 0)
		fields := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\t")
		// model, reply key, request, input without the cached part, output, cache read, cache write
		if got, want := strings.Join(fields[13:20], ","), "gpt-test-model,codex:12,,6,3,4,0"; got != want {
			t.Errorf("codex usage fields %q, want %q", got, want)
		}
		want := strings.TrimSuffix(name, ".jsonl")
		if fields[25] != want {
			t.Errorf("usage session %q, want full rollout id %q", fields[25], want)
		}
		rows = append(rows, fields[25])
	}
	if rows[0] == rows[1] {
		t.Fatalf("rollouts sharing a prefix collapsed to %q", rows[0])
	}
	var b bytes.Buffer
	eventRow(&b, &file{src: transcript.Source{ID: "session"}}, &transcript.Event{Reply: &transcript.Reply{ID: "without-usage", Model: "claude-test-opus"}}, 0)
	fields := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\t")
	if fields[14] != "" || fields[15] != "" {
		t.Fatalf("reply without usage was included in usage keys: %q", fields[14:16])
	}
}

// flat_len is the length transcript.Short gives the text the row stores, the shown one: line breaks, CRLF, runs of
// unicode spaces, images, empty and blank texts.
func TestEventRowFlatLen(t *testing.T) {
	t.Parallel()
	col := evCol(t, "flat_len")
	for _, ev := range []transcript.Event{
		{Text: ""}, {Text: " \t\r\n 　 "}, {Text: "слово"}, {Text: "  a  b\n\nc  "}, {Text: "строка\r\nещё\r\n"},
		{Text: "a b  c　d\u0085e"}, {Text: "картинка", Images: 2}, {Images: 1},
		{Text: strings.Repeat("слово  за\tсловом\n", 300)},
	} {
		var b bytes.Buffer
		eventRow(&b, &file{src: transcript.Source{ID: "session"}}, &ev, 0)
		fields := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\t")
		want := strconv.Itoa(utf8.RuneCountInString(transcript.Short(ev.Shown(), 0)))
		if len(fields) != len(strings.Split(eventColumns, ",")) || fields[col] != want {
			t.Errorf("%q with %d images: flat_len %q of %d columns, want %s", ev.Text, ev.Images, fields[col], len(fields), want)
		}
	}
}

// A Codex report repeating the previous total is no call: the row has no usage key, and writing it does not panic.
func TestEventRowCodexRepeatHasNoUsageKey(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	eventRow(&b, &file{kind: "codex", src: transcript.Source{ID: "0199abcd", Path: "/synthetic/rollout-x.jsonl"}}, &transcript.Event{
		Line: 7, Tokens: &transcript.Tokens{Model: "gpt-test-model", Repeat: true, Last: &transcript.TokenUsage{Input: 10, Output: 3}},
	}, 0)
	fields := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\t")
	if got := strings.Join(fields[13:20], ","); got != ",,,0,0,0,0" {
		t.Fatalf("repeated report usage fields %q, want none", got)
	}
}

func tsvRows(data []byte) [][]string {
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil
	}
	var rows [][]string
	for line := range strings.SplitSeq(text, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		for i := range fields {
			fields[i] = transcriptdb.TSVUnescape(fields[i])
		}
		rows = append(rows, fields)
	}
	return rows
}

func unescape(s string) string { return transcriptdb.TSVUnescape(s) }
