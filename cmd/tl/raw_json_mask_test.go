package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMaskJSONLineMixedSecrets(t *testing.T) {
	plainMask(t)
	secret := "sk" + "-proj-" + strings.Repeat("x9Y8", 6)
	line := `{"password":123456789123456789,"key":"` + secret + `"}`
	got, err := maskJSONLine(line)
	if err != nil || !json.Valid([]byte(got)) || strings.Contains(got, secret) || strings.Contains(got, "123456789123456789") {
		t.Fatalf("mixed secrets: %q, %v", got, err)
	}
}

func TestRawJSONMaxCountsEvents(t *testing.T) {
	e := fakeHome(t)
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000006",
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"m1","content":[{"type":"text","text":"first unique"}]}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:01Z","message":{"id":"m2","content":[{"type":"tool_use","id":"a","name":"Bash","input":{"command":"echo A"}},{"type":"tool_use","id":"b","name":"Bash","input":{"command":"echo B"}}]}}`,
	)
	probeServe(t, []string{path}, nil)
	code, out, diag := runTL(t, e, "--all", "--role", "all", "--raw", `"type"`, "--max", "2", "--json")
	if code != 0 || strings.Count(out, "\n") != 1 || strings.Contains(out, "first unique") || !strings.Contains(out, "echo A") || !strings.Contains(out, "echo B") {
		t.Fatalf("max events: code %d, output %q, stderr %q", code, out, diag)
	}
}

type signalWriter struct {
	bytes.Buffer
	wrote chan struct{}
}

func (w *signalWriter) Write(p []byte) (int, error) {
	select {
	case w.wrote <- struct{}{}:
	default:
	}
	return w.Buffer.Write(p)
}

func TestRawJSONStreamsBeforeQueryEnds(t *testing.T) {
	e := fakeHome(t)
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000006",
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"m1","content":[{"type":"text","text":"hello"}]}}`)
	ch := newFakeCH(t, []string{path}, nil)
	out := &signalWriter{wrote: make(chan struct{}, 1)}
	streamed := make(chan bool, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("log_comment") != "tl:raw-json" {
			ch.ServeHTTP(w, r)
			return
		}
		_, _ = io.WriteString(w, "1\t1\t{\"type\":\"assistant\"}\n")
		w.(http.Flusher).Flush()
		select {
		case <-out.wrote:
			streamed <- true
		case <-time.After(time.Second):
			streamed <- false
		}
	}))
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	opts, err := parseArgs([]string{"--all", "--role", "all", "--raw", `"type"`, "--max", "0", "--json"}, e.now)
	if err != nil {
		t.Fatal(err)
	}
	var diag bytes.Buffer
	code := run(opts, e, out, &diag)
	if code != 0 || !<-streamed {
		t.Fatalf("output was not streamed: code %d, stderr %q", code, diag.String())
	}
}

func TestRawJSONDeadlineKeepsOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "1\t1\t{\"type\":\"first\"}\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	client, err := newCHClient(srv.URL, "default")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	d := &dbPath{c: client, ctx: ctx}
	var out, diag bytes.Buffer
	code, err := d.writeRawJSON([]rawRef{{fileID: 1, line: 1}}, &out, &diag)
	if err != nil || code == 0 || out.String() != "{\"type\":\"first\"}\n" ||
		!strings.Contains(diag.String(), "incomplete") || !strings.Contains(diag.String(), "--since") || !strings.Contains(diag.String(), "--max") {
		t.Fatalf("deadline: code %d, err %v, out %q, stderr %q", code, err, out.String(), diag.String())
	}
}
