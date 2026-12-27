package transcriptdb

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestSelectTSVCompressedAnswer(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Errorf("Accept-Encoding = %q", r.Header.Get("Accept-Encoding"))
		}
		if r.URL.Query().Get("enable_http_compression") != "1" {
			t.Errorf("enable_http_compression = %q", r.URL.Query().Get("enable_http_compression"))
		}
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		_, _ = io.WriteString(compressed, "one\ttwo\n")
		_ = compressed.Close()
	}))
	defer s.Close()
	c, err := New(s.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := c.SelectTSV(context.Background(), Query{Name: "compressed", SQL: "SELECT 1", Compress: true})
	if err != nil || len(rows) != 1 || len(rows[0]) != 2 || rows[0][0] != "one" || rows[0][1] != "two" {
		t.Fatalf("rows %q, %v", rows, err)
	}
}

func TestSelectSendsSettingsParamsAndToolName(t *testing.T) {
	var comments []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		body, _ := io.ReadAll(r.Body)
		comments = append(comments, q.Get("log_comment"))
		if q.Get("readonly") != "1" || q.Get("database") != "db1" || q.Get("max_threads") != "2" || q.Get("param_v") != `a\tb` ||
			string(body) != "SELECT {v:String} FORMAT TabSeparated" {
			t.Errorf("request %s %q", r.URL.RawQuery, body)
		}
		io.WriteString(w, "a\\tb\tx\\\\y\n\\N\t\\n\n")
	}))
	defer s.Close()
	c, err := New(s.URL, "db1")
	if err != nil {
		t.Fatal(err)
	}
	named := c.WithTool("mytool")
	for _, cl := range []*Client{c, named} {
		rows, err := cl.SelectTSV(context.Background(), Query{Name: "q1", SQL: "SELECT {v:String}", Params: map[string]string{"v": String("a\tb")},
			Settings: url.Values{"max_threads": {"2"}, "readonly": {"0"}}})
		if err != nil || len(rows) != 2 || rows[0][0] != "a\tb" || rows[0][1] != `x\y` || rows[1][0] != "" || rows[1][1] != "\n" {
			t.Fatalf("rows %q, %v", rows, err)
		}
	}
	if strings.Join(comments, ",") != "transcriptdb:q1,mytool:q1" || c.DB() != "db1" {
		t.Fatalf("log_comment %v", comments)
	}
}

// TestSelectSendsTable: the statement and the rows of the table go as a multipart form, the columns and the format
// as parameters beside the settings every query has.
func TestSelectSendsTable(t *testing.T) {
	rows := strings.Repeat("7\t[1,2]\n", 100_000)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("readonly") != "1" || q.Get("log_comment") != "transcriptdb:q1" || q.Get("param_v") != "x" ||
			q.Get("sent_structure") != "id UInt64, lines Array(UInt32)" || q.Get("sent_format") != "TabSeparated" {
			t.Errorf("request %s", r.URL.RawQuery)
		}
		if got := r.FormValue("query"); got != "SELECT id FROM sent FORMAT TabSeparated" {
			t.Errorf("query %q", got)
		}
		file, _, err := r.FormFile("sent")
		if err != nil {
			t.Errorf("table: %v", err)
			return
		}
		defer file.Close()
		if got, err := io.ReadAll(file); err != nil || string(got) != rows {
			t.Errorf("table: %d bytes, %v", len(got), err)
		}
		io.WriteString(w, "7\n")
	}))
	defer s.Close()
	c, err := New(s.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.SelectTSV(context.Background(), Query{Name: "q1", SQL: "SELECT id FROM sent", Params: map[string]string{"v": "x"},
		Table: &Table{Name: "sent", Columns: "id UInt64, lines Array(UInt32)", TSV: rows}})
	if err != nil || len(got) != 1 || got[0][0] != "7" {
		t.Fatalf("rows %q, %v", got, err)
	}
}

// TestSelectSendsLongArraysAsTable: a server that takes no more than its own settings allow in the address and in a
// field gets any list.
func TestSelectSendsLongArraysAsTable(t *testing.T) {
	ids := make([]uint64, 300_000)
	for i := range ids {
		ids[i] = uint64(i)
	}
	words := make([]string, 10_000)
	for i := range words {
		words[i] = "it's a\\b\t\r\n"
	}
	pairs := "[" + strings.Repeat("(1,2),", 10_000) + "(3,4)]"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if len(r.URL.RawQuery) > 1<<20 {
			t.Errorf("an address of %d bytes", len(r.URL.RawQuery))
		}
		if q.Has("param_ids") || q.Has("param_words") || q.Get("param_short") != "[1]" || len(q.Get("param_text")) != longArray || q.Get("readonly") != "1" ||
			q.Get("akit_arrays_structure") != "p_ids Array(UInt64), p_pairs Array(Tuple(UInt64, DateTime64(3, 'UTC'))), p_words Array(String)" || q.Get("akit_arrays_format") != "TabSeparated" ||
			q.Get("sent_structure") != "id UInt64" || q.Get("sent_format") != "TabSeparated" {
			t.Errorf("request %.500s", r.URL.RawQuery)
		}
		if got := r.FormValue("query"); got != "SELECT transform(a, (SELECT p_ids FROM akit_arrays), (SELECT p_ids FROM akit_arrays)) FROM sent WHERE a IN (SELECT arrayJoin(p_ids) FROM akit_arrays)"+
			" AND hasAny(b, (SELECT p_words FROM akit_arrays)) AND c IN {short:Array(UInt64)} AND d = {text:String} AND (e, f) IN (SELECT arrayJoin(p_pairs) FROM akit_arrays) FORMAT TabSeparated" {
			t.Errorf("query %q", got)
		}
		for name, want := range map[string]string{"sent": "7\n", "akit_arrays": Uints(ids) + "\t" + pairs + "\t[" + strings.TrimSuffix(strings.Repeat(`'it\'s a\\b\t\r\n',`, len(words)), ",") + "]\n"} {
			file, _, err := r.FormFile(name)
			if err != nil {
				t.Errorf("table: %v", err)
				continue
			}
			if got, err := io.ReadAll(file); err != nil || string(got) != want {
				t.Errorf("table %s: %d bytes, want %d, %v", name, len(got), len(want), err)
			}
			file.Close()
		}
		io.WriteString(w, "7\n")
	}))
	defer s.Close()
	c, err := New(s.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]string{"ids": Uints(ids), "words": Strings(words), "pairs": pairs, "short": "[1]", "text": strings.Repeat("x", longArray)}
	got, err := c.SelectTSV(context.Background(), Query{Name: "q1", SQL: "SELECT transform(a, {ids:Array(UInt64)}, {ids:Array(UInt64)}) FROM sent WHERE a IN {ids:Array(UInt64)}" +
		" AND hasAny(b, {words:Array(String)}) AND c IN {short:Array(UInt64)} AND d = {text:String} AND (e, f) IN {pairs:Array(Tuple(UInt64, DateTime64(3, 'UTC')))}", Params: params, Table: &Table{Name: "sent", Columns: "id UInt64", TSV: "7\n"}})
	if err != nil || len(got) != 1 || got[0][0] != "7" {
		t.Fatalf("rows %q, %v", got, err)
	}
	if len(params) != 5 {
		t.Errorf("the parameters of the caller changed: %d", len(params))
	}
}

func TestEachTSVStopsOnCallerError(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "1\n2\n3\n")
	}))
	defer s.Close()
	c, _ := New(s.URL, "tr")
	stop := errors.New("enough")
	var seen int
	err := c.EachTSV(context.Background(), Query{Name: "n", SQL: "SELECT 1"}, func([]string) error {
		seen++
		if seen == 2 {
			return stop
		}
		return nil
	})
	if err != stop || seen != 2 {
		t.Fatalf("err %v after %d rows", err, seen)
	}
}

func TestSelectExceptionInsideAnswer(t *testing.T) {
	tag := "tag1"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-ClickHouse-Exception-Tag", "tag1")
		w.Header().Set("X-ClickHouse-Exception-Code", "241")
		io.WriteString(w, "1\n\r\n__exception__\r\n"+tag+"\nCode: 241. Memory limit exceeded\n")
	}))
	defer s.Close()
	c, _ := New(s.URL, "tr")
	// the caller sees the rows and the error of the server, not the empty line between them
	err := c.EachTSV(context.Background(), Query{Name: "n", SQL: "SELECT 1"}, func(row []string) error {
		if len(row) != 1 || row[0] != "1" {
			return fmt.Errorf("row %q", row)
		}
		return nil
	})
	var server *ServerError
	if !errors.As(err, &server) || !strings.Contains(err.Error(), "Memory limit") || !IsSourceError(err) {
		t.Fatalf("exception block: %v", err)
	}
	tag = "other" // not the block of the server: its text is not the server's word
	if _, err := c.Select(t.Context(), "n", "SELECT 1", nil); !errors.As(err, &server) || strings.Contains(err.Error(), "Memory limit") {
		t.Errorf("a block with another tag: %v", err)
	}
}

// The memory of the whole server is held by other queries, which end; the limit of the query itself is not passed later.
func TestSelectAsksAgainForMemory(t *testing.T) {
	pauses := memoryPauses
	t.Cleanup(func() { memoryPauses = pauses })
	memoryPauses = []time.Duration{time.Millisecond, time.Millisecond}
	for _, tc := range []struct {
		name, message string
		refusals, ask int
		answered      bool
	}{
		{"passes", "(total) memory limit exceeded: would use 3.1 GiB", 2, 3, true},
		{"stays", "(total) memory limit exceeded: would use 3.1 GiB", 9, 3, false},
		{"the query itself", "Query memory limit exceeded: would use 2.1 GiB", 1, 1, false},
	} {
		asked := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if asked++; asked <= tc.refusals {
				w.Header().Set("X-ClickHouse-Exception-Code", "241")
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, "Code: 241. DB::Exception: "+tc.message)
				return
			}
			io.WriteString(w, "1\n")
		}))
		c, _ := New(s.URL, "tr")
		rows, err := c.SelectTSV(t.Context(), Query{Name: "n", SQL: "SELECT 1"})
		s.Close()
		if asked != tc.ask || (err == nil) != tc.answered || tc.answered != (len(rows) == 1) {
			t.Errorf("%s: asked %d times, rows %v, err %v", tc.name, asked, rows, err)
		}
	}
}

// The caller ends the wait for the memory: the answer names both the refusal and the reason of the end.
func TestSelectStopsWaitingForMemory(t *testing.T) {
	stop := errors.New("enough")
	ctx, reason := context.WithCancelCause(t.Context())
	asked := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		time.AfterFunc(50*time.Millisecond, func() { reason(stop) }) // the first pause is half a second
		w.Header().Set("X-ClickHouse-Exception-Code", "241")
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "Code: 241. DB::Exception: (total) memory limit exceeded: would use 3.1 GiB")
	}))
	defer s.Close()
	c, _ := New(s.URL, "tr")
	_, err := c.SelectTSV(ctx, Query{Name: "n", SQL: "SELECT 1"})
	var refused *ServerError
	if asked != 1 || !errors.Is(err, stop) || !errors.As(err, &refused) {
		t.Errorf("asked %d times, err %v", asked, err)
	}
}

func TestSelectUnavailable(t *testing.T) {
	c, err := New("http://127.0.0.1:9", "tr")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Select(ctx, "n", "SELECT 1", nil); !errors.Is(err, ErrUnavailable) || !IsSourceError(err) {
		t.Fatalf("no server: %v", err)
	}
	for _, cut := range []error{io.ErrUnexpectedEOF, &net.OpError{Op: "read", Err: errors.New("connection reset")}, context.DeadlineExceeded} {
		broken := c.WithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(io.MultiReader(strings.NewReader("1\n"), iotest.ErrReader(cut)))}, nil
		}))
		if _, err := broken.Select(ctx, "n", "SELECT 1", nil); !errors.Is(err, ErrUnavailable) || !errors.Is(err, cut) {
			t.Errorf("answer cut by %v: %v", cut, err)
		}
	}
}

func TestNewRejectsBadAddress(t *testing.T) {
	for _, tc := range [][2]string{{"127.0.0.1:18123", "tr"}, {"http://h:1", "tr;drop"}, {"http://h:1", ""}} {
		if _, err := New(tc[0], tc[1]); err == nil {
			t.Errorf("New(%q, %q) accepted", tc[0], tc[1])
		}
	}
	t.Setenv("TL_CLICKHOUSE_URL", "")
	t.Setenv("TL_CLICKHOUSE_DB", "")
	if c, err := NewFromEnv(); err != nil || c.DB() != "tr" || c.base != "http://127.0.0.1:18123/" {
		t.Fatalf("defaults: %+v %v", c, err)
	}
}

func TestParamEncoding(t *testing.T) {
	if got := Strings([]string{`a'b`, `c\d`}); got != `['a\'b','c\\d']` {
		t.Errorf("Strings = %s", got)
	}
	if got := Uints([]uint64{1, 22}); got != "[1,22]" {
		t.Errorf("Uints = %s", got)
	}
	if got := Time(time.Date(2026, 1, 2, 3, 4, 5, 6e6, time.FixedZone("x", -3600))); got != "2026-01-02 04:04:05.006" {
		t.Errorf("Time = %s", got)
	}
	for _, s := range []string{"plain", "tab\tnl\ncr\rbs\\nul\x00"} {
		if got := TSVUnescape(TSVEscape(s)); got != s {
			t.Errorf("TSV round trip %q -> %q", s, got)
		}
	}
	if got := TSVUnescape(`cut\t\`); got != "cut\t\\" {
		t.Errorf("a backslash at the end: %q", got)
	}
	if got, want := TSVEscape("\\\t\n\r\x00\b\f\a\v"), `\\\t\n\r\0\b\f\a\v`; got != want {
		t.Errorf("TSVEscape = %s, want %s", got, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWithTransportReplacesOnlyTheTransport(t *testing.T) {
	c, err := New("http://db.invalid:1", "db")
	if err != nil {
		t.Fatal(err)
	}
	c.hc.Timeout = time.Minute
	network := c.hc.Transport
	asked := 0
	other := c.WithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		asked++
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	if err := other.Ping(t.Context()); err != nil || asked != 1 {
		t.Errorf("ping: %v, asked %d times", err, asked)
	}
	if other.hc.Timeout != time.Minute || c.hc.Transport != network {
		t.Errorf("timeout %s, the transport of the first client kept: %t", other.hc.Timeout, c.hc.Transport == network)
	}
}
