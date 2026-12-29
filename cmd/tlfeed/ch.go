package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

// server is the ClickHouse HTTP interface: one POST per statement, the standard library only.
type server struct {
	base   string
	hc     *http.Client
	reader *transcriptdb.Client // every SELECT
}

func newServer(base string) (*server, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("bad --url %q: want http://host:port", base)
	}
	// The queries name their database themselves, and the first one comes before the loader's own exists. A query has
	// its own limit of time, longer than the client's wait for headers.
	reader, err := transcriptdb.New(base, "system")
	if err != nil {
		return nil, err
	}
	return &server{base: strings.TrimRight(base, "/") + "/", hc: &http.Client{}, reader: reader.WithTool("tlfeed").WithHeaderTimeout(0)}, nil
}

// chError is an error the server answered with; its text is the first line of the server's message.
type chError struct {
	status int
	code   string
	msg    string
}

func (e *chError) Error() string {
	return fmt.Sprintf("clickhouse: HTTP %d, code %s: %s", e.status, e.code, e.msg)
}

// post runs one statement. With body, the statement goes in the URL and body is its data (an INSERT); without,
// the statement is the body. The answer is copied to out when given. timeout 0 — no limit.
func (s *server) post(ctx context.Context, query string, body io.Reader, settings url.Values, out io.Writer, timeout time.Duration) error {
	_, err := s.send(ctx, query, body, settings, out, timeout)
	return err
}

// insert runs an INSERT and returns how many rows the server wrote, from its X-ClickHouse-Summary: the rows a
// WHERE of the INSERT SELECT let through, a repeat dropped by the deduplication token counted as written.
func (s *server) insert(ctx context.Context, query string, body io.Reader, settings url.Values, timeout time.Duration) (int64, error) {
	h, err := s.send(ctx, query, body, settings, nil, timeout)
	if err != nil {
		return 0, err
	}
	sum, err := transcriptdb.ParseSummary(h)
	if err != nil {
		raw := h.Get("X-ClickHouse-Summary")
		return 0, fmt.Errorf("clickhouse: insert answered without a summary of written rows (%q): %w", shorten(raw, 100), err)
	}
	n, err := strconv.ParseInt(sum["written_rows"], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("clickhouse: written_rows %q: %w", sum["written_rows"], err)
	}
	return n, nil
}

func (s *server) send(ctx context.Context, query string, body io.Reader, settings url.Values, out io.Writer, timeout time.Duration) (http.Header, error) {
	params := url.Values{}
	maps.Copy(params, settings)
	if body == nil {
		body = strings.NewReader(query)
	} else {
		params.Set("query", query)
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"?"+params.Encode(), body)
	if err != nil {
		return nil, fmt.Errorf("clickhouse request: %w", err)
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, rerr := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if rerr != nil {
			msg = append(msg, " (answer cut: "+rerr.Error()+")"...)
		}
		first, _, _ := strings.Cut(strings.TrimSpace(string(msg)), "\n")
		return nil, &chError{status: resp.StatusCode, code: resp.Header.Get("X-ClickHouse-Exception-Code"), msg: shorten(first, 300)}
	}
	if out == nil {
		out = io.Discard
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return nil, fmt.Errorf("clickhouse answer: %w", err)
	}
	return resp.Header, nil
}

// query runs a statement and returns its answer.
func (s *server) query(ctx context.Context, q string, timeout time.Duration) ([]byte, error) {
	var b bytes.Buffer
	err := s.post(ctx, q, nil, nil, &b, timeout)
	return b.Bytes(), err
}

// selectTSV returns the rows of a SELECT; an exception inside a begun answer is an error too. timeout 0 — no limit.
func (s *server) selectTSV(ctx context.Context, q string, timeout time.Duration, settings url.Values) ([][]string, error) {
	var rows [][]string
	err := s.eachTSV(ctx, q, timeout, settings, func(row []string) error {
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// selectValue returns the only value of a SELECT.
func (s *server) selectValue(ctx context.Context, q string, timeout time.Duration) (string, error) {
	rows, err := s.selectTSV(ctx, q, timeout, nil)
	if err != nil {
		return "", err
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		return "", fmt.Errorf("clickhouse: %d rows instead of one value: %s", len(rows), shorten(q, 100))
	}
	return strings.TrimSpace(rows[0][0]), nil
}

// eachTSV gives fn the rows of a SELECT one by one, as they come.
func (s *server) eachTSV(ctx context.Context, q string, timeout time.Duration, settings url.Values, fn func([]string) error) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return s.reader.EachTSV(ctx, transcriptdb.Query{SQL: q, Settings: settings}, fn)
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

var errStopped = errors.New("stopped")
