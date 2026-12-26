package transcriptdb

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestEachJSONCarriesStatsOnSuccessAndErrors(t *testing.T) {
	mode := "ok"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, _ := io.ReadAll(r.Body)
		if !strings.HasSuffix(string(query), "FORMAT JSONEachRow") {
			t.Error("expected JSONEachRow query")
		}
		if s := r.URL.Query(); s.Get("wait_end_of_query") != "1" || s.Get("max_bytes_to_read") != "100" {
			t.Errorf("settings %v: the volume is whole only at the end of the query", s)
		}
		w.Header().Set("X-ClickHouse-Query-Id", "qid")
		w.Header().Set("X-ClickHouse-Summary", `{"read_rows":"7","read_bytes":"91"}`)
		if mode == "server" {
			w.Header().Set("X-ClickHouse-Exception-Code", "307")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "too many bytes\n")
			return
		}
		if mode == "exception" {
			w.Header().Set("X-ClickHouse-Exception-Tag", "tag1")
			w.Header().Set("X-ClickHouse-Exception-Code", "241")
			_, _ = io.WriteString(w, "{\"n\":1}\r\n{\"n\":2}\r\n__exception__\r\ntag1\r\nCode: 241. boom\n17 tag1\r\n__exception__\r\n")
			return
		}
		_, _ = io.WriteString(w, "{\"n\":1}\n{\"n\":2}\n")
	}))
	defer s.Close()
	c, err := New(s.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	q := Query{Name: "json", SQL: "SELECT 1", Settings: url.Values{"max_bytes_to_read": {"100"}}}
	var rows []json.RawMessage
	stats, err := c.EachJSON(context.Background(), q, func(row json.RawMessage) error { rows = append(rows, row); return nil })
	if err != nil || stats.ID != "qid" || stats.ReadRows != 7 || stats.ReadBytes != 91 || len(rows) != 2 {
		t.Fatalf("stats=%+v rows=%q err=%v", stats, rows, err)
	}
	callerErr := errors.New("stop")
	stats, err = c.EachJSON(context.Background(), q, func(json.RawMessage) error { return callerErr })
	if !errors.Is(err, callerErr) || stats.ReadBytes != 91 {
		t.Fatalf("callback stats=%+v err=%v", stats, err)
	}
	mode = "exception"
	rows = nil
	stats, err = c.EachJSON(context.Background(), q, func(row json.RawMessage) error { rows = append(rows, row); return nil })
	var midstreamErr *ServerError
	if len(rows) != 2 || stats.ReadBytes != 91 || !errors.As(err, &midstreamErr) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("exception stats=%+v rows=%q err=%v", stats, rows, err)
	}
	mode = "server"
	stats, err = c.EachJSON(context.Background(), q, func(json.RawMessage) error { return nil })
	var serverErr *ServerError
	if stats.ReadBytes != 91 || !errors.As(err, &serverErr) || serverErr.Code() != "307" {
		t.Fatalf("server stats=%+v err=%v", stats, err)
	}
}

func TestEachJSONRequiresSummaryAndQueryID(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "{}\n") }))
	defer s.Close()
	c, _ := New(s.URL, "tr")
	stats, err := c.EachJSON(context.Background(), Query{SQL: "SELECT 1"}, func(json.RawMessage) error { return nil })
	if !errors.Is(err, ErrNoQueryStats) || stats.ReadRows != 0 {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
}

// A refusal without the volume says so beside the error of the server: a caller must not take it for nothing read.
func TestEachJSONRefusedWithoutVolume(t *testing.T) {
	for _, test := range []struct {
		summary string
		unknown bool
	}{{"", true}, {`{"read_rows":"7"}`, true}, {`{"read_rows":7,"read_bytes":91}`, false}} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-ClickHouse-Query-Id", "qid")
			w.Header().Set("X-ClickHouse-Exception-Code", "307")
			w.Header().Set("Content-Encoding", "gzip")
			if test.summary != "" {
				w.Header().Set("X-ClickHouse-Summary", test.summary)
			}
			w.WriteHeader(http.StatusInternalServerError)
			z := gzip.NewWriter(w)
			_, _ = io.WriteString(z, "too many bytes\n")
			_ = z.Close()
		}))
		defer s.Close()
		c, err := New(s.URL, "tr")
		if err != nil {
			t.Fatal(err)
		}
		stats, err := c.EachJSON(context.Background(), Query{SQL: "SELECT 1", Compress: true}, func(json.RawMessage) error { return nil })
		var refused *ServerError
		if !errors.As(err, &refused) || refused.Code() != "307" || !strings.Contains(err.Error(), "too many bytes") {
			t.Errorf("%s: %v, want the error of the server", test.summary, err)
		}
		if errors.Is(err, ErrNoQueryStats) != test.unknown || !test.unknown && stats.ReadBytes != 91 {
			t.Errorf("%s: stats=%+v err=%v, want the volume unknown: %v", test.summary, stats, err, test.unknown)
		}
	}
}

func TestWithHeaderTimeoutCanBeDisabled(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(40 * time.Millisecond)
		w.Header().Set("X-ClickHouse-Query-Id", "qid")
		w.Header().Set("X-ClickHouse-Summary", `{"read_rows":"0","read_bytes":"0"}`)
		_, _ = io.WriteString(w, "")
	}))
	defer s.Close()
	c, _ := New(s.URL, "tr")
	q := Query{SQL: "SELECT 1"}
	var admitted int
	c = c.WithQueryAdmission(func(ctx context.Context, _ url.Values) (context.Context, func(), error) {
		admitted++
		return ctx, func() {}, nil
	})
	if _, err := c.WithHeaderTimeout(10*time.Millisecond).EachJSON(context.Background(), q, func(json.RawMessage) error { return nil }); err == nil {
		t.Fatal("expected header timeout")
	}
	if _, err := c.WithHeaderTimeout(0).EachJSON(context.Background(), q, func(json.RawMessage) error { return nil }); err != nil {
		t.Fatalf("disabled timeout: %v", err)
	}
	if admitted != 2 {
		t.Fatalf("header timeout copy lost query admission: called %d times", admitted)
	}
}
