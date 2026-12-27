package main

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// escape writes s as one TabSeparated field: the bytes that end a field or a row, and the escape itself, are escaped;
// anything else, invalid UTF-8 too, goes as is, so a raw line comes back byte for byte.
func escape(b *bytes.Buffer, s []byte) {
	start := 0
	for i, c := range s {
		var escaped string
		switch c {
		case '\\':
			escaped = `\\`
		case '\t':
			escaped = `\t`
		case '\n':
			escaped = `\n`
		case '\r':
			escaped = `\r`
		case 0:
			escaped = `\0`
		}
		if escaped != "" {
			b.Write(s[start:i])
			b.WriteString(escaped)
			start = i + 1
		}
	}
	b.Write(s[start:])
}

func escapeString(b *bytes.Buffer, s string) {
	start := 0
	for i := 0; i < len(s); i++ {
		var escaped string
		switch s[i] {
		case '\\':
			escaped = `\\`
		case '\t':
			escaped = `\t`
		case '\n':
			escaped = `\n`
		case '\r':
			escaped = `\r`
		case 0:
			escaped = `\0`
		}
		if escaped != "" {
			b.WriteString(s[start:i])
			b.WriteString(escaped)
			start = i + 1
		}
	}
	b.WriteString(s[start:])
}

// unescape reads a TabSeparated field of a server answer.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 == len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case '0':
			b.WriteByte(0)
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// row writes fields as one TabSeparated row; strings are escaped, numbers and times are written as they are.
type row struct{ b *bytes.Buffer }

func (r row) sep()           { r.b.WriteByte('\t') }
func (r row) end()           { r.b.WriteByte('\n') }
func (r row) str(s string)   { escapeString(r.b, s); r.sep() }
func (r row) num(n uint64)   { r.b.WriteString(strconv.FormatUint(n, 10)); r.sep() }
func (r row) signed(n int64) { r.b.WriteString(strconv.FormatInt(max(n, 0), 10)); r.sep() }
func (r row) flag(v bool)    { r.b.WriteString(strconv.FormatBool(v)); r.sep() }
func (r row) last(s string)  { escapeString(r.b, s); r.end() }
func (r row) ms(t time.Time) { r.b.WriteString(msTime(t)); r.sep() }

// lastYear — the last one DateTime64 holds; a year of five digits would make the server refuse the whole insert.
const lastYear = 2299

var maxMS = time.Date(lastYear, 12, 31, 23, 59, 59, 999e6, time.UTC)

func msTime(t time.Time) string {
	if t.After(maxMS) {
		t = maxMS
	}
	if t.IsZero() || t.Before(time.Unix(0, 0)) {
		return "1970-01-01 00:00:00.000"
	}
	return t.UTC().Format("2006-01-02 15:04:05.000")
}

const (
	rawColumns   = "file_id, line, off, raw"
	lineColumns  = "ts, file_id, line, role, line_raw"
	eventColumns = "ts, file_id, session, kind, project, line, seq, role, who, text, images, error, subtype, model, reply_id, " +
		"request_id, in_tok, out_tok, cache_read, cache_write, cache_write_5m, cache_write_1h, fast, geo, cwd, usage_session, flat_len, " +
		"prompt_id, account, limits"
	fileColumns = "file_id, path, kind, project, session, parent, name, description, size, ingested, lines, ev_lines, mtime, inode, " +
		"first_ts, last_ts, start_ts, start_lines, bad, tail, gen, dirty, ver, cwd, ul_lines, ul_sweep, account, agent_id, agent_type, " +
		"parent_agent_id, tool_use_id, is_fork, el_from, cut_lines"
	waitColumns = "ver, file_id, line, seq, rec, ts, started, call_id, message_id, who, sidechain, bg, poll, running, session, command, err_text, ts_ns, started_ns, gen"
	// usageColumns — the columns of usage as usage_mv fills them from events
	usageColumns = "file_id, ts, session, project, model, reply_id, request_id, in_tok, out_tok, cache_read, cache_write, cache_write_5m, " +
		"cache_write_1h, fast, geo, line, cwd, prompt_id, account"
)

// rawRow — one line of a file, without its '\n'.
func rawRow(b *bytes.Buffer, id uint64, line int, off int64, raw []byte) {
	r := row{b}
	r.num(id)
	r.num(uint64(line))
	r.num(uint64(off))
	escape(b, raw)
	r.end()
}

// lineRow — a line that has events, the first of them e.
func lineRow(b *bytes.Buffer, id uint64, at time.Time, e *transcript.Event, raw []byte) {
	r := row{b}
	r.ms(at)
	r.num(id)
	r.num(uint64(e.Line))
	r.str(string(e.Role))
	escape(b, raw)
	r.end()
}

// eventRow — one event as tl shows it: text is Shown(), the reply's usage goes to its token columns. flat_len is
// the length of the text as a listing flattens it: tl reads only the start of a long text and needs its length.
func eventRow(b *bytes.Buffer, f *file, e *transcript.Event, seq uint16) {
	r := row{b}
	r.ms(e.Time)
	r.num(f.id)
	r.str(f.src.ID)
	r.str(f.kind)
	r.str(f.project)
	r.num(uint64(e.Line))
	r.num(uint64(seq))
	r.str(string(e.Role))
	r.str(e.Who)
	shown := e.Shown()
	r.str(shown)
	r.num(uint64(min(max(e.Images, 0), 65535)))
	r.flag(e.Error)
	r.str(e.Subtype)
	var model, id, req string
	var in, out, cr, cw, w5, w1 int64
	var fast bool
	var geo string
	if e.Reply != nil {
		if u := e.Reply.Usage; u != nil {
			model, id, req = e.Reply.Model, e.Reply.ID, e.Reply.RequestID
			in, out, cr, cw, w5, w1, fast, geo = u.Input, u.Output, u.CacheRead, u.CacheWrite, u.Write5m, u.Write1h, u.Fast, u.Geo
		}
	} else if u := e.Tokens.PriceUsage(); u != nil {
		// a report without last_token_usage or repeating the previous total is no call: no usage key
		model = e.Tokens.Model
		id = fmt.Sprintf("codex:%d", e.Line)
		in, out, cr, cw = u.Input, u.Output, u.CacheRead, u.CacheWrite
	}
	r.str(model)
	r.str(id)
	r.str(req)
	r.signed(in)
	r.signed(out)
	r.signed(cr)
	r.signed(cw)
	r.signed(w5)
	r.signed(w1)
	r.flag(fast)
	r.str(geo)
	r.str(e.Cwd)
	if transcriptdb.IsCodexKind(f.kind) {
		r.str(strings.TrimSuffix(filepath.Base(f.src.Path), ".jsonl"))
	} else if f.src.ParentID != "" {
		r.str(f.src.ParentID)
	} else {
		r.str(f.src.ID)
	}
	r.num(min(uint64(utf8.RuneCountInString(transcript.Short(shown, 0))), math.MaxUint32))
	r.str(e.Turn)
	var account string
	if e.Tokens != nil {
		account = e.Tokens.Account
	}
	r.str(account)
	r.last(limitsField(e.Tokens))
}

// limitsField — the rate_limits of a Codex token count as the limits column of events keeps them:
// used1|window1|resets1|used2|window2|resets2|plan, a window that is not there with empty fields; "" — none.
func limitsField(t *transcript.Tokens) string {
	if t == nil || t.Limits == nil {
		return ""
	}
	parts := make([]string, 0, 7)
	for _, w := range []*transcript.RateWindow{t.Limits.Primary, t.Limits.Secondary} {
		if w == nil {
			parts = append(parts, "", "", "")
			continue
		}
		parts = append(parts, strconv.FormatFloat(w.UsedPercent, 'f', -1, 64), strconv.FormatInt(w.WindowMinutes, 10),
			strconv.FormatInt(w.ResetsAt, 10))
	}
	// the plan is the last field: '|' in it stays in it
	return strings.Join(append(parts, t.Limits.PlanType), "|")
}

// waitRow — one wait record of the file; rec is cmd, out or done.
func waitRow(b *bytes.Buffer, f *file, w *waitrec.Record, seq uint16, rec string) {
	r := row{b}
	r.num(waitrec.Version)
	r.num(f.id)
	r.num(uint64(w.Line))
	r.num(uint64(seq))
	r.str(rec)
	r.ms(w.Time)
	r.ms(w.Started)
	r.str(w.CallID)
	r.str(w.MessageID)
	r.str(w.Who)
	r.flag(w.Sidechain)
	r.flag(w.BG)
	r.flag(w.Poll)
	r.flag(w.Running)
	r.str(w.Session)
	r.str(w.Command)
	r.str(w.ErrText)
	r.num(subMS(w.Time))
	r.num(subMS(w.Started))
	r.last(strconv.FormatUint(f.gen, 10))
}

// subMS — the nanoseconds of t past its millisecond.
func subMS(t time.Time) uint64 { return uint64(t.Nanosecond() % int(time.Millisecond)) }

// fileRow — the state of a file after this pass. A dirty row is written before rows past its lines and ev_lines
// are sent: if the loader stops before the clean row, the next start deletes them and loads them again. Its size
// is 0, so that the next start looks at the file whatever its size.
func fileRow(b *bytes.Buffer, f *file, ver uint64, dirty bool) {
	size, flag := uint64(max(f.size, 0)), uint64(0)
	if dirty {
		size, flag = 0, 1
	}
	r := row{b}
	r.num(f.id)
	r.str(f.src.Path)
	r.str(f.kind)
	r.str(f.project)
	r.str(f.src.ID)
	r.str(f.src.ParentID)
	r.str(f.name)
	r.str(f.src.Description)
	r.num(size)
	r.num(uint64(f.ingested))
	r.num(uint64(f.lines))
	r.num(uint64(f.evLines))
	r.ms(f.mtime)
	r.num(f.inode)
	r.ms(f.first)
	r.ms(f.last)
	if f.start.found {
		r.ms(f.start.at)
	} else {
		r.ms(time.Time{})
	}
	r.num(uint64(f.start.lines))
	r.num(uint64(max(f.bad, 0)))
	r.num(f.tail)
	r.num(f.gen)
	r.num(flag)
	r.b.WriteString(strconv.FormatUint(ver, 10))
	r.sep()
	r.str(f.cwd)
	r.num(uint64(max(f.ulLines, 0)))
	sweep := uint64(0)
	if f.ulSweep {
		sweep = 1
	}
	r.num(sweep)
	r.str(f.account)
	r.str(transcript.SubAgentID(f.src.Path))
	a := f.src.Agent
	r.str(a.Type)
	r.str(a.ParentAgent)
	r.str(a.ToolUseID)
	r.flag(a.Fork)
	r.num(uint64(f.elFrom))
	r.b.WriteString(strconv.Itoa(f.cut))
	r.end()
}

// fields reads typed fields of one answer row; the first field that does not parse is kept in err, and the
// caller checks err once after reading them all.
type fields struct {
	row []string
	err error
}

func (p *fields) uint(i int) uint64 {
	n, err := strconv.ParseUint(p.field(i), 10, 64)
	p.fail(i, err)
	return n
}

func (p *fields) int(i int) int {
	n, err := strconv.Atoi(p.field(i))
	p.fail(i, err)
	return n
}

// time reads a DateTime or DateTime64 field; the epoch (a time never set) is the zero time.
func (p *fields) time(i int) time.Time {
	at, err := time.ParseInLocation("2006-01-02 15:04:05.999", p.field(i), time.UTC)
	p.fail(i, err)
	if at.Unix() <= 0 {
		return time.Time{}
	}
	return at
}

func (p *fields) field(i int) string {
	if i >= len(p.row) {
		p.fail(i, errors.New("no such field"))
		return "0"
	}
	return p.row[i]
}

func (p *fields) fail(i int, err error) {
	if err != nil && p.err == nil {
		p.err = fmt.Errorf("field %d of %q: %w", i+1, strings.Join(p.row, "\t"), err)
	}
}
