// Package transcriptdb reads agent transcripts from the ClickHouse database the tlfeed loader fills: files (one row
// per transcript, its newest version under FINAL), raw (the lines of a file as they are on disk) and usage (token
// usage of the model replies). The client is read-only: every query goes with readonly=1.
//
// A tool picks the database by TL_BACKEND, db by default (SourceFromEnv, Backend), or explicitly (Connect, New); the address is
// TL_CLICKHOUSE_URL and TL_CLICKHOUSE_DB. Lines of a file come from raw only when the database holds all of them in
// order: a gap, a cut answer or a file not loaded to its end is a SourceError, and Open reads such a file from disk.
package transcriptdb

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiseeq/akit/v2/pause"
)

// Defaults of the database the transcript loader fills; TL_CLICKHOUSE_URL and TL_CLICKHOUSE_DB change them.
const (
	defaultClickHouseURL = "http://127.0.0.1:18123"
	defaultClickHouseDB  = "tr"
)

// Client is the ClickHouse HTTP interface, standard library only. Every request is read-only: readonly=1 goes
// with the settings of each query, so the server refuses anything that writes.
type Client struct {
	base  string
	db    string
	tool  string
	hc    *http.Client
	admit QueryAdmission
}

// defaultTool tags the queries of a client no tool has named (WithTool).
const defaultTool = "transcriptdb"

// NewFromEnv creates a client from TL_CLICKHOUSE_URL and TL_CLICKHOUSE_DB.
func NewFromEnv() (*Client, error) {
	base := os.Getenv("TL_CLICKHOUSE_URL")
	if base == "" {
		base = defaultClickHouseURL
	}
	db := os.Getenv("TL_CLICKHOUSE_DB")
	if db == "" {
		db = defaultClickHouseDB
	}
	return New(base, db)
}

// New creates a client for the given HTTP endpoint and database name.
func New(base, db string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("bad TL_CLICKHOUSE_URL %q: want http://host:port", base)
	}
	if db == "" || strings.Trim(db, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
		return nil, fmt.Errorf("bad TL_CLICKHOUSE_DB %q: want a plain name", db)
	}
	// Idle connections are kept for parallel readers (several files at once), not for two as by default.
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: dialTimeout}).DialContext,
		ResponseHeaderTimeout: headerTimeout, IdleConnTimeout: 90 * time.Second, MaxIdleConnsPerHost: 16}
	return &Client{base: strings.TrimRight(base, "/") + "/", db: db, tool: defaultTool, hc: &http.Client{Transport: tr}}, nil
}

// QueryAdmission may wait for capacity and set per-request settings. On success
// it returns the request context and a release function called after the
// response body is closed, or immediately if the request fails.
type QueryAdmission func(context.Context, url.Values) (context.Context, func(), error)

// WithQueryAdmission returns a copy that calls admit once per SQL request.
// Row callbacks must finish before starting another query in the same pool.
func (c *Client) WithQueryAdmission(admit QueryAdmission) *Client {
	d := *c
	d.admit = admit
	return &d
}

type readTimeoutKey struct{}

type readTimeout struct {
	timer *time.Timer
	limit time.Duration
}

// WithReadTimeout starts a timer for one admitted request. It bounds the wait
// for headers and each subsequent body read, excluding time spent handling data.
// Call it from QueryAdmission and cancel it when releasing the slot.
func WithReadTimeout(ctx context.Context, limit time.Duration, cause error) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(limit, func() { cancel(cause) })
	return context.WithValue(ctx, readTimeoutKey{}, &readTimeout{timer, limit}), func() {
		timer.Stop()
		cancel(nil)
	}
}

type admittedBody struct {
	ctx       context.Context
	body      io.ReadCloser
	idle      *readTimeout
	stop      func() bool
	closeBody func()
	closeErr  error
}

// A callback may be blocked writing to a pipe whose reader needs this slot.
// Close on cancellation independently of the callback, always before release.
func watchBody(ctx context.Context, body io.ReadCloser, release func()) *admittedBody {
	idle, _ := ctx.Value(readTimeoutKey{}).(*readTimeout)
	if idle != nil {
		idle.timer.Stop()
	}
	b := &admittedBody{ctx: ctx, body: body, idle: idle}
	b.closeBody = sync.OnceFunc(func() {
		defer release()
		b.closeErr = body.Close()
	})
	b.stop = context.AfterFunc(ctx, b.closeBody)
	return b
}

func (b *admittedBody) Read(p []byte) (int, error) {
	if err := context.Cause(b.ctx); err != nil {
		return 0, err
	}
	if b.idle != nil {
		b.idle.timer.Reset(b.idle.limit)
		defer b.idle.timer.Stop()
	}
	n, err := b.body.Read(p)
	if cause := context.Cause(b.ctx); cause != nil {
		return n, cause
	}
	return n, err
}

func (b *admittedBody) Close() error {
	b.stop()
	b.closeBody()
	return b.closeErr
}

// WithTransport returns a client that sends its requests through rt: a test serves them without a network.
func (c *Client) WithTransport(rt http.RoundTripper) *Client {
	hc := *c.hc
	hc.Transport = rt
	d := *c
	d.hc = &hc
	return &d
}

// Ping asks the server's /ping; nil — it answered OK.
func (c *Client) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"ping", nil)
	if err != nil {
		return fmt.Errorf("ping: %w", err)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("ping: %w", err)
	}
	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("ping: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ping: %s", resp.Status)
	}
	return nil
}

// WithTool is a copy of the client whose queries carry log_comment "<tool>:<query name>", so system.query_log tells
// the tool that sent them. The copy shares the connections of c.
func (c *Client) WithTool(tool string) *Client {
	d := *c
	d.tool = tool
	return &d
}

// WithHeaderTimeout returns a client with a different wait for response headers. Zero disables that timeout.
func (c *Client) WithHeaderTimeout(timeout time.Duration) *Client {
	d := *c
	hc := *c.hc
	tr, ok := c.hc.Transport.(*http.Transport)
	if ok {
		copyTransport := tr.Clone()
		copyTransport.ResponseHeaderTimeout = timeout
		hc.Transport = copyTransport
	}
	d.hc = &hc
	return &d
}

// DB is the database name the client reads.
func (c *Client) DB() string { return c.db }

// dialTimeout and headerTimeout bound a server that does not take the connection or does not start the answer:
// a query that sorts sends its header after the sort, which takes seconds over days of events.
const (
	dialTimeout   = 3 * time.Second
	headerTimeout = 30 * time.Second
)

// ErrUnavailable marks an answer that did not come: no connection, a refused or cut one, or the time ran out.
var ErrUnavailable = errors.New("database unavailable")

// ServerError is an error the server answered with: the first line of its message.
type ServerError struct {
	status int
	code   string
	msg    string
}

func (e *ServerError) Error() string {
	return fmt.Sprintf("clickhouse: HTTP %d, code %s: %s", e.status, e.code, e.msg)
}

// Code is the number of the ClickHouse error, as "307" for TOO_MANY_BYTES; empty when the server gave none.
func (e *ServerError) Code() string { return e.code }

// Busy reports whether the server refused the query because too many ran at once.
func (e *ServerError) Busy() bool { return e.code == tooManyQueries }

// outOfTotalMemory reports whether the limit of the whole server refused the query, not the limit of one query.
func (e *ServerError) outOfTotalMemory() bool {
	return e.code == memoryLimit && strings.Contains(e.msg, "(total) memory limit exceeded")
}

// UnknownColumn reports whether the query names a column the table does not have.
func (e *ServerError) UnknownColumn() bool { return e.code == unknownIdentifier }

// tooManyQueries is TOO_MANY_SIMULTANEOUS_QUERIES, unknownIdentifier UNKNOWN_IDENTIFIER, memoryLimit
// MEMORY_LIMIT_EXCEEDED.
const (
	tooManyQueries    = "202"
	unknownIdentifier = "47"
	memoryLimit       = "241"
)

// Query is one read: the statement with typed parameters, their values and the settings of this query.
// Name goes to log_comment after the tool name, so the query is found in system.query_log by it.
type Query struct {
	Name     string
	SQL      string
	Params   map[string]string
	Settings url.Values
	Compress bool
	Table    *Table
}

// Table is rows sent with a query: the query reads them as a table of that name, and the server drops them after it.
type Table struct {
	Name    string
	Columns string // as in CREATE TABLE: "file_id UInt64, lines Array(UInt32)"
	TSV     string // the rows in TabSeparated
}

// Select is SelectTSV of a query without its own settings: the name for log_comment, the statement and parameters.
func (c *Client) Select(ctx context.Context, name, sql string, params map[string]string) ([][]string, error) {
	return c.SelectTSV(ctx, Query{Name: name, SQL: sql, Params: params})
}

// SelectTSV executes a read-only query and returns its TabSeparated rows.
func (c *Client) SelectTSV(ctx context.Context, q Query) ([][]string, error) {
	var rows [][]string
	err := c.EachTSV(ctx, q, func(fields []string) error {
		rows = append(rows, fields)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// EachTSV executes a read-only query and gives fn its TabSeparated rows one by one, unescaped, as they come: a large
// answer is not held whole. An error of fn stops the read and is returned as is.
func (c *Client) EachTSV(ctx context.Context, q Query, fn func(fields []string) error) error {
	q.SQL += " FORMAT TabSeparated"
	resp, err := c.post(ctx, q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return walkResponse(ctx, resp, q.Compress, func(line []byte) error {
		fields := strings.Split(string(line), "\t")
		for i := range fields {
			fields[i] = TSVUnescape(fields[i])
		}
		return fn(fields)
	})
}

// ErrNoQueryStats means that how much a query read is unknown: the answer lacks the headers that tell it, or they are
// malformed. It comes joined with the error of the query, if there is one.
var ErrNoQueryStats = errors.New("clickhouse: the read volume of the query is unknown")

// QueryStats is the ClickHouse identity and read volume reported for a query.
type QueryStats struct {
	ID        string
	ReadRows  uint64
	ReadBytes uint64
}

// EachJSON executes q as JSONEachRow, calling fn once per raw JSON row. Stats accompany every outcome, including
// server errors and errors returned by fn. When the server did not tell the volume, the error is ErrNoQueryStats too, and
// the zeroes of the stats say nothing.
//
// The volume comes in a header, so the server is told to finish the query before it answers: a header sent with the
// first rows would hold what was read by then. A query longer than the wait for headers needs WithHeaderTimeout.
func (c *Client) EachJSON(ctx context.Context, q Query, fn func(json.RawMessage) error) (QueryStats, error) {
	q.SQL += " FORMAT JSONEachRow"
	settings := url.Values{}
	maps.Copy(settings, q.Settings)
	settings.Set("wait_end_of_query", "1")
	settings.Set("send_progress_in_http_headers", "0")
	q.Settings = settings
	resp, err := c.postResponse(ctx, q)
	if err != nil {
		return QueryStats{}, err
	}
	stats, statsErr := parseQueryStats(resp.Header)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return stats, errors.Join(readServerError(resp), statsErr)
	}
	walkErr := walkResponse(ctx, resp, q.Compress, func(line []byte) error {
		return fn(json.RawMessage(bytes.Clone(line)))
	})
	return stats, errors.Join(walkErr, statsErr)
}

// walkResponse reads a ClickHouse body as lines, including compressed answers, exception blocks, and transport errors.
func walkResponse(ctx context.Context, resp *http.Response, compress bool, fn func([]byte) error) error {
	var answer io.Reader = resp.Body
	if compress {
		compressed, err := gzip.NewReader(resp.Body)
		if err != nil {
			return fmt.Errorf("clickhouse answer gzip: %w", err)
		}
		defer compressed.Close()
		answer = compressed
	}
	br := bufio.NewReaderSize(answer, 1<<20)
	// An error after the first rows comes inside the answer, the status 200 already sent: a block between lines
	// "__exception__\r" with the tag of the header. A row cannot hold a bare \r: TabSeparated and JSON escape it.
	tag := resp.Header.Get("X-ClickHouse-Exception-Tag")
	for {
		line, readErr := br.ReadBytes('\n')
		if tag != "" && bytes.Equal(line, []byte("__exception__\r\n")) {
			return exceptionBlock(br, tag, resp.Header.Get("X-ClickHouse-Exception-Code"))
		}
		line = bytes.TrimSuffix(line, []byte{'\n'})
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) > 0 {
			if err := fn(line); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			if IsTransportError(readErr) || ctx.Err() != nil {
				return fmt.Errorf("%w: answer cut: %w", ErrUnavailable, readErr)
			}
			return fmt.Errorf("clickhouse answer: %w", readErr)
		}
	}
}

func parseQueryStats(h http.Header) (QueryStats, error) {
	sum, err := ParseSummary(h)
	if err != nil {
		return QueryStats{ID: h.Get("X-ClickHouse-Query-Id")}, fmt.Errorf("%w: %w", ErrNoQueryStats, err)
	}
	rows, e1 := strconv.ParseUint(sum["read_rows"], 10, 64)
	bytesRead, e2 := strconv.ParseUint(sum["read_bytes"], 10, 64)
	stats := QueryStats{ID: h.Get("X-ClickHouse-Query-Id"), ReadRows: rows, ReadBytes: bytesRead}
	if e1 != nil || e2 != nil {
		return stats, fmt.Errorf("%w: read_rows=%q read_bytes=%q", ErrNoQueryStats, sum["read_rows"], sum["read_bytes"])
	}
	return stats, nil
}

// ParseSummary decodes ClickHouse's X-ClickHouse-Summary header fields.
func ParseSummary(h http.Header) (map[string]string, error) {
	raw := h.Get("X-ClickHouse-Summary")
	if raw == "" {
		return nil, errors.New("clickhouse: missing query summary")
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, fmt.Errorf("clickhouse: invalid query summary: %w", err)
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		text := string(value) // the server writes numbers as strings, but not all of its versions must
		if text[0] == '"' {
			if err := json.Unmarshal(value, &text); err != nil {
				return nil, fmt.Errorf("clickhouse: invalid query summary field %s: %w", key, err)
			}
		}
		out[key] = text
	}
	return out, nil
}

// post sends the statement of q as it is, its format clause included, and returns the answer of status 200; any
// other status is a ServerError with the first line of the message, no answer — ErrUnavailable. A query refused for the
// memory other queries hold is asked again: they end in seconds.
func (c *Client) post(ctx context.Context, q Query) (*http.Response, error) {
	for _, wait := range memoryPauses {
		resp, err := c.postOnce(ctx, q)
		if server := (*ServerError)(nil); !errors.As(err, &server) || !server.outOfTotalMemory() {
			return resp, err
		}
		if pause.For(ctx, wait) != nil {
			return nil, errors.Join(err, context.Cause(ctx))
		}
	}
	return c.postOnce(ctx, q)
}

// memoryPauses are the waits before a query refused for the memory of the whole server is asked again.
var memoryPauses = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}

func (c *Client) postOnce(ctx context.Context, q Query) (*http.Response, error) {
	resp, err := c.postResponse(ctx, q)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readServerError(resp)
	}
	return resp, nil
}

func readServerError(resp *http.Response) error {
	var body io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		if plain, err := gzip.NewReader(resp.Body); err == nil {
			defer plain.Close()
			body = plain
		}
	}
	msg, rerr := io.ReadAll(io.LimitReader(body, 4096))
	if rerr != nil {
		msg = append(msg, " (answer cut: "+rerr.Error()+")"...)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(msg)), "\n")
	return &ServerError{status: resp.StatusCode, code: resp.Header.Get("X-ClickHouse-Exception-Code"), msg: first}
}

// postResponse sends the statement of q and returns the answer whatever its status is; no answer is ErrUnavailable.
func (c *Client) postResponse(ctx context.Context, q Query) (*http.Response, error) {
	params := url.Values{}
	maps.Copy(params, q.Settings)
	params.Set("database", c.db)
	params.Set("log_comment", c.tool+":"+q.Name)
	if q.Compress {
		params.Set("enable_http_compression", "1")
	}
	var tables []*Table
	if q.Table != nil {
		tables = append(tables, q.Table)
	}
	if t := longArrays(&q); t != nil {
		tables = append(tables, t)
	}
	for name, value := range q.Params {
		params.Set("param_"+name, value)
	}
	var body io.Reader = strings.NewReader(q.SQL)
	contentType := ""
	if len(tables) > 0 {
		for _, t := range tables {
			params.Set(t.Name+"_structure", t.Columns)
			params.Set(t.Name+"_format", "TabSeparated")
		}
		form, formType, err := tableForm(q.SQL, tables)
		if err != nil {
			return nil, fmt.Errorf("clickhouse request: %w", err)
		}
		body, contentType = form, formType
	}
	var release func()
	if c.admit != nil {
		var err error
		ctx, release, err = c.admit(ctx, params)
		if err != nil {
			return nil, err
		}
		defer func() {
			if release != nil {
				release()
			}
		}()
	}
	params.Set("readonly", "1")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"?"+params.Encode(), body)
	if err != nil {
		return nil, fmt.Errorf("clickhouse request: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	// The server is local; a compressed answer would only spend CPU on both ends.
	if q.Compress {
		req.Header.Set("Accept-Encoding", "gzip")
	} else {
		req.Header.Set("Accept-Encoding", "identity")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if release != nil {
		resp.Body = watchBody(ctx, resp.Body, release)
		release = nil // the response owns the slot, including on HTTP errors
	}
	return resp, nil
}

// longArray is the length from which an array parameter goes as a table: the server reads it there several times as
// fast, and the address of a request and the fields of a form have limits.
const longArray = 32 << 10

// arraysTable is the table of the array parameters that are too long: one row, a column each.
const arraysTable = "akit_arrays"

// rowEnds spells what ends a field or a row of a table, inside the strings of an array.
var rowEnds = strings.NewReplacer("\t", `\t`, "\n", `\n`, "\r", `\r`)

// longArrays takes the long array parameters out of q and makes a table of them, nil when there are none.
func longArrays(q *Query) *Table {
	var columns, values []string
	params := maps.Clone(q.Params)
	for _, name := range slices.Sorted(maps.Keys(q.Params)) {
		value := q.Params[name]
		if len(value) < longArray {
			continue
		}
		param := regexp.MustCompile(`(IN )?\{` + regexp.QuoteMeta(name) + `:(Array\([^{}]+\))\}`)
		kind := param.FindStringSubmatch(q.SQL)
		if kind == nil {
			continue
		}
		column := "p_" + name
		q.SQL = param.ReplaceAllStringFunc(q.SQL, func(use string) string {
			if strings.HasPrefix(use, "IN ") {
				return "IN (SELECT arrayJoin(" + column + ") FROM " + arraysTable + ")"
			}
			return "(SELECT " + column + " FROM " + arraysTable + ")"
		})
		columns, values = append(columns, column+" "+kind[2]), append(values, rowEnds.Replace(value))
		delete(params, name)
	}
	if len(columns) == 0 {
		return nil
	}
	q.Params = params
	return &Table{Name: arraysTable, Columns: strings.Join(columns, ", "), TSV: strings.Join(values, "\t") + "\n"}
}

// tableForm is the multipart body of a query with tables: the statement and the rows of each table as a file.
func tableForm(sql string, tables []*Table) (*bytes.Buffer, string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("query", sql); err != nil {
		return nil, "", fmt.Errorf("query: %w", err)
	}
	for _, t := range tables {
		rows, err := form.CreateFormFile(t.Name, t.Name)
		if err != nil {
			return nil, "", fmt.Errorf("table %s: %w", t.Name, err)
		}
		if _, err := io.WriteString(rows, t.TSV); err != nil {
			return nil, "", fmt.Errorf("table %s: %w", t.Name, err)
		}
	}
	if err := form.Close(); err != nil {
		return nil, "", fmt.Errorf("form: %w", err)
	}
	return &body, form.FormDataContentType(), nil
}

// exceptionBlock reads the error the server wrote after the rows it had sent.
func exceptionBlock(br *bufio.Reader, tag, code string) error {
	e := &ServerError{status: http.StatusOK, code: code, msg: "an exception block cut or with another tag"}
	got, err := br.ReadString('\n')
	if err != nil || strings.TrimRight(got, "\r\n") != tag {
		return e
	}
	if msg, err := br.ReadString('\n'); err == nil || msg != "" {
		e.msg = strings.TrimSpace(msg)
	}
	return e
}

// IsTransportError reports whether err indicates a broken or timed-out transport.
func IsTransportError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded)
}

// TSVUnescape decodes a TabSeparated field.
func TSVUnescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 == len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'a':
			b.WriteByte('\a')
		case 'v':
			b.WriteByte('\v')
		case '0':
			b.WriteByte(0)
		case 'N':
			// \N is NULL; no column read here is Nullable
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

var tsvEscapes = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`, "\x00", `\0`, "\b", `\b`, "\f", `\f`, "\a", `\a`, "\v", `\v`)

// TSVEscape encodes a TabSeparated field.
func TSVEscape(s string) string { return tsvEscapes.Replace(s) }

// String encodes a String query parameter value.
func String(s string) string { return TSVEscape(s) }

// Strings encodes an Array(String) query parameter value.
func Strings(values []string) string { return ArrayParam(values, Quote) }

// Uints encodes an Array(UInt64) query parameter value.
func Uints(values []uint64) string {
	return ArrayParam(values, func(v uint64) string { return strconv.FormatUint(v, 10) })
}

// ArrayParam encodes the contents of an array query parameter.
func ArrayParam[T any](values []T, literal func(T) string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, v := range values {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(literal(v))
	}
	b.WriteByte(']')
	return b.String()
}

// Quote escapes a string literal inside a ClickHouse array parameter.
func Quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// Time formats a DateTime64(3, 'UTC') query parameter value.
func Time(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.000")
}
