package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

const (
	eventRetentionDays    = int(transcript.EventRetention / (24 * time.Hour))
	eventUsageRebuildDays = eventRetentionDays - 1
)

// retainedEventKinds is the SQL form of transcript.EventKeptForever.
var retainedEventKinds = "kind IN (" + sqlList(transcript.KeptForeverKinds) + ") AND role IN (" +
	sqlList(transcript.KeptForeverRoles) + ")"

func sqlList[T ~string](values []T) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = "'" + string(v) + "'"
	}
	return strings.Join(quoted, ", ")
}

func eventTTL() string {
	return waitTTL() + " WHERE NOT (" + retainedEventKinds + ")"
}

// waitTTL — wait_calls rows go when the cmd and out rows of events do: none of these is kept forever.
func waitTTL() string {
	return "toDateTime(ts) + INTERVAL " + strconv.Itoa(eventRetentionDays) + " DAY DELETE"
}

func eventRetained(at time.Time, kind, role string, now time.Time) bool {
	cutoff := transcript.EventRetentionBoundary(now).Add(-24 * time.Hour)
	return at.UTC().Truncate(time.Second).After(cutoff) || transcript.EventKeptForever(kind, transcript.Role(role))
}

func eventRetentionPredicate(column string) string {
	return "(" + eventWithinRetention(column) + " OR (" + retainedEventKinds + "))"
}

func eventWithinRetention(column string) string {
	return "toDateTime(" + column + ") + INTERVAL " + strconv.Itoa(eventRetentionDays) + " DAY > now()"
}

func eventRetentionPredicateAt(column string, at time.Time) string {
	return strings.Replace(eventRetentionPredicate(column), eventWithinRetention(column), eventWithinRetentionAt(column, at, eventRetentionDays), 1)
}

func eventWithinRetentionAt(column string, at time.Time, days int) string {
	return "toDateTime(" + column + ") + INTERVAL " + strconv.Itoa(days) + " DAY > toDateTime('" + at.UTC().Format("2006-01-02 15:04:05") + "', 'UTC')"
}

// schema creates the tables of one database; every statement is idempotent, so it runs at every start. TTL is
// applied when events is created; an existing table keeps its current TTL until explicitly altered.
// Layout (role, kind, file_id, line) with a time-ordered file id and granule 1024 is the one measured as the best
// on the corpus; raw keeps every line as is, so a file is rebuilt from it byte for byte, but for the
// images cut out of old transcripts (images.go) and the lines of files.cut_lines.
// files is rewritten for the newest file ids on every pass, so its newest part takes a merge per insert; the merge cap
// bounds that part: once it passes 512 KiB it stays as is and a new small one starts. FINAL drops the old versions left
// in capped parts, about a thousand rows a day and one for each file loaded anew; the merge at the start of a following
// loader takes them out (merge.go).
//
//nolint:sql-runtime-ddl the loader owns its schema: idempotent CREATE ... IF NOT EXISTS run at every start
const schema = `
CREATE DATABASE IF NOT EXISTS {db};

CREATE TABLE IF NOT EXISTS {db}.files
(
    file_id UInt64,                       -- (unix seconds of the first event << 22) | low 22 bits of fnv64a(path)
    path String,
    kind LowCardinality(String),          -- claude | sub | codex | codex-ext
    project LowCardinality(String),       -- Claude project folder, worker:<task>, or the cwd of codex-ext as one
    session String,                       -- short id as tl prints it
    parent String,                        -- the parent session of a subagent
    name String,                          -- agent-name of the session
    description String,                   -- description from the subagent metadata file
    cwd String,                            -- working directory from a codex rollout header
    size UInt64,                          -- file size at the last pass
    ingested UInt64,                      -- bytes up to the last complete line already in raw
    lines UInt32,                         -- complete lines already in raw
    ev_lines UInt32,                      -- lines whose events are already in events
    mtime DateTime64(3, 'UTC'),
    inode UInt64,
    first_ts DateTime64(3, 'UTC'),
    last_ts DateTime64(3, 'UTC'),
    -- the start of the transcript as transcript.LineStart gives it: the first timestamp of its first 64 lines, 0 when none
    start_ts DateTime64(3, 'UTC') DEFAULT 0,
    -- first lines looked at for start_ts; 0 on rows loaded before the column until tlfeed --fill-starts
    start_lines UInt8 DEFAULT 0,
    bad UInt32,                           -- lines the parser could not read
    tail UInt64,                          -- first 8 bytes of sha256 of the last 256 ingested bytes
    gen UInt64,                           -- generation: new at every delete of rows to load them again, never the same for two loaders
    dirty UInt8,                          -- 1: rows past lines and ev_lines may be in raw, events and wait_calls; size is 0 then
    ver UInt64,                           -- write order: the latest row of a file wins
    -- lines whose usage keys usage_log has taken; a row loaded before the column counts its ev_lines as taken
    ul_lines UInt32 DEFAULT ev_lines,
    ul_sweep UInt8 DEFAULT 0,             -- 1: the file was loaded anew, usage_log takes every key it has for it again
    account LowCardinality(String) DEFAULT '', -- Codex: creator_account_id of the first session_meta
    agent_id String DEFAULT '',           -- subagent: the agent id of its file name
    agent_type LowCardinality(String) DEFAULT '', -- subagent: from its metadata file, as the next three
    parent_agent_id String DEFAULT '',    -- the agent that started it; empty: the main session
    tool_use_id String DEFAULT '',        -- the call that started it
    is_fork Bool DEFAULT false,
    -- lines up to this one have no rows in event_lines yet; the default, all of them: a loader without the table wrote the row
    el_from UInt32 DEFAULT 4294967295,
    cut_lines UInt32 DEFAULT 0,           -- lines too long for raw, there without the pictures and other files inside them
    stale Bool DEFAULT false,             -- the last look could not read the file: size and mtime are of lines raw may lack
    -- a reader of what changed since a version skips the granules without it; an older table gets the index built in merge.go
    INDEX ver_mm ver TYPE minmax GRANULARITY 1
)
ENGINE = ReplacingMergeTree(ver)
ORDER BY file_id
SETTINGS max_bytes_to_merge_at_max_space_in_pool = 524288;

ALTER TABLE {db}.files MODIFY COLUMN gen UInt64;
ALTER TABLE {db}.files MODIFY COLUMN mtime DateTime64(3, 'UTC');
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS description String AFTER name;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS cwd String AFTER description;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS start_ts DateTime64(3, 'UTC') DEFAULT 0 AFTER last_ts;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS start_lines UInt8 DEFAULT 0 AFTER start_ts;
ALTER TABLE {db}.files MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 524288;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS ul_lines UInt32 DEFAULT ev_lines AFTER ver;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS ul_sweep UInt8 DEFAULT 0 AFTER ul_lines;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS account LowCardinality(String) DEFAULT '' AFTER ul_sweep;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS agent_id String DEFAULT '' AFTER account;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS agent_type LowCardinality(String) DEFAULT '' AFTER agent_id;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS parent_agent_id String DEFAULT '' AFTER agent_type;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS tool_use_id String DEFAULT '' AFTER parent_agent_id;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS is_fork Bool DEFAULT false AFTER tool_use_id;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS el_from UInt32 DEFAULT 4294967295 AFTER is_fork;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS cut_lines UInt32 DEFAULT 0 AFTER el_from;
ALTER TABLE {db}.files ADD COLUMN IF NOT EXISTS stale Bool DEFAULT false AFTER cut_lines;
ALTER TABLE {db}.files ADD INDEX IF NOT EXISTS ver_mm ver TYPE minmax GRANULARITY 1;

CREATE TABLE IF NOT EXISTS {db}.raw
(
    file_id UInt64,
    line UInt32 CODEC(Delta, ZSTD(1)),
    off UInt64 CODEC(Delta, ZSTD(1)),     -- byte offset of the line in the file
    raw String CODEC(ZSTD(3)),            -- the line without '\n'
    loaded_at DateTime64(3, 'UTC') DEFAULT now64(3) CODEC(Delta, ZSTD(1))
)
ENGINE = MergeTree
ORDER BY (file_id, line)
SETTINGS index_granularity = 1024, index_granularity_bytes = 1048576, non_replicated_deduplication_window = 10000;

CREATE TABLE IF NOT EXISTS {db}.events
(
    ts DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    file_id UInt64,
    session String CODEC(ZSTD(1)),
    kind LowCardinality(String),
    project LowCardinality(String),
    line UInt32 CODEC(Delta, ZSTD(1)),
    seq UInt16 DEFAULT 0,
    role Enum8('user' = 1, 'ask' = 2, 'peer' = 3, 'agent' = 4, 'think' = 5, 'cmd' = 6, 'out' = 7, 'attach' = 8, 'note' = 9),
    who LowCardinality(String),
    text String CODEC(ZSTD(3)),
    images UInt16,
    error Bool,
    subtype LowCardinality(String),
    model LowCardinality(String),
    reply_id String CODEC(ZSTD(1)),
    request_id String CODEC(ZSTD(1)),
    in_tok UInt64,
    out_tok UInt64,
    cache_read UInt64,
    cache_write UInt64,
    cache_write_5m UInt64 DEFAULT 0,
    cache_write_1h UInt64 DEFAULT 0,
    fast Bool DEFAULT false,
    geo LowCardinality(String) DEFAULT '',
    cwd LowCardinality(String),
    usage_session String DEFAULT '',
    -- characters of transcript.Short(text, 0); 0 on rows loaded before the column, until they are recounted
    flat_len UInt32 DEFAULT 0,
    prompt_id String DEFAULT '' CODEC(ZSTD(1)), -- Claude: the turn (transcript.Event.Turn)
    account LowCardinality(String) DEFAULT '', -- Codex token counts: the account of the last session_meta
    -- Codex token counts: rate_limits as used1|window1|resets1|used2|window2|resets2|plan, '' when none
    limits String DEFAULT '' CODEC(ZSTD(1)),
    head String MATERIALIZED substringUTF8(text, 1, 300) CODEC(ZSTD(3)),
    hay String MATERIALIZED lowerUTF8(concat(who, ' ', text)) CODEC(LZ4),
    INDEX hay_ng hay TYPE text(tokenizer = ngrams(3)),
    INDEX ts_mm ts TYPE minmax GRANULARITY 1
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(ts)
ORDER BY (role, kind, file_id, line)
TTL {event_ttl}
-- 128 KiB granules: a search over two days reads half as many bytes of text as with 1 MiB granules
SETTINGS index_granularity = 1024, index_granularity_bytes = 131072, non_replicated_deduplication_window = 10000, merge_with_ttl_timeout = 604800;

ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS seq UInt16 DEFAULT 0 AFTER line;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS cache_write_5m UInt64 DEFAULT 0 AFTER cache_write;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS cache_write_1h UInt64 DEFAULT 0 AFTER cache_write_5m;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS fast Bool DEFAULT false AFTER cache_write_1h;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS geo LowCardinality(String) DEFAULT '' AFTER fast;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS usage_session String DEFAULT '' AFTER cwd;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS flat_len UInt32 DEFAULT 0 AFTER usage_session;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS prompt_id String DEFAULT '' CODEC(ZSTD(1)) AFTER flat_len;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS account LowCardinality(String) DEFAULT '' AFTER prompt_id;
ALTER TABLE {db}.events ADD COLUMN IF NOT EXISTS limits String DEFAULT '' CODEC(ZSTD(1)) AFTER account;

-- The lines of raw that have events, once each: a search of raw lines (tl --raw) shows no others. Base64 is cut out, a
-- byte JSON cannot hold (\x02) in its place. The index tok holds the words of a line: tl finds in its dictionary those
-- that hold a needle. The index piece holds the pieces of Cyrillic words and the places where two words meet, for a
-- needle of several words. A line is of the week of its events, so a week goes whole when it expires. role, the one of
-- the first event, keeps like lines together. files.el_from tells from which line on the rows are there (lines.go).
-- The merge cap of 512 MiB is for the mutation that takes deleted rows off the disk (APPLY DELETED MASK): it builds both
-- text indexes of a part anew in memory, two to three times the size of a part under the cap, and the server has 3 GiB
-- for everything.
CREATE TABLE IF NOT EXISTS {db}.event_lines
(
    ts DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    file_id UInt64,
    line UInt32 CODEC(Delta, ZSTD(1)),
    role Enum8('user' = 1, 'ask' = 2, 'peer' = 3, 'agent' = 4, 'think' = 5, 'cmd' = 6, 'out' = 7, 'attach' = 8, 'note' = 9),
    line_raw String EPHEMERAL,            -- the line as raw has it
    raw String DEFAULT {line_kept} CODEC(LZ4HC(9)), -- a search of common words reads most of it: ZSTD takes a third more CPU, a seventh less disk
    INDEX tok {line_words} TYPE text(tokenizer = splitByNonAlpha),
    INDEX piece {line_pieces} TYPE text(tokenizer = array)
)
ENGINE = MergeTree
PARTITION BY toMonday(ts)
ORDER BY (role, file_id, line)
TTL {wait_ttl}
SETTINGS index_granularity = 1024, index_granularity_bytes = 131072, non_replicated_deduplication_window = 10000, ttl_only_drop_parts = 1, max_bytes_to_merge_at_max_space_in_pool = 536870912
COMMENT '{pieces_built}';
ALTER TABLE {db}.event_lines MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 536870912;
ALTER TABLE {db}.event_lines ADD INDEX IF NOT EXISTS piece {line_pieces} TYPE text(tokenizer = array);

CREATE TABLE IF NOT EXISTS {db}.replies
(
    ts DateTime64(3, 'UTC'),
    file_id UInt64,
    session String,
    project LowCardinality(String),
    line UInt32,
    role Enum8('user' = 1, 'ask' = 2, 'peer' = 3, 'agent' = 4, 'think' = 5, 'cmd' = 6, 'out' = 7, 'attach' = 8, 'note' = 9),
    text String,
    hay String
)
ENGINE = MergeTree
ORDER BY ts
SETTINGS non_replicated_deduplication_window = 10000;

-- The commands, their outputs and the Codex command results (done) of the lines loaded since the table is there: one row
-- for each cmd and out row of events, with the same file_id, line, seq and ts. Earlier lines get none, and neither do
-- lines a loader without the table sent: a reader compares the rows with events before it counts on them. So nothing
-- merges rows of one key: a row stored twice, or left by a loader that did not know the table, shows in that comparison.
-- A loader without the table that loads a file anew deletes its events, not its rows: their lines may say other things
-- now with the same times. Such a loader moves the file to a new generation, so a reader takes only the rows of the
-- generation of the file; rows written before gen was a column have none. The loader compares rows of another generation
-- with raw at its start and takes those that agree into the generation of their file (adopt.go).
CREATE TABLE IF NOT EXISTS {db}.wait_calls
(
    ver UInt16,                           -- waitrec.Version of the code that wrote the row
    file_id UInt64,
    line UInt32 CODEC(Delta, ZSTD(1)),
    seq UInt16,                           -- as in events; 0 for done
    rec Enum8('cmd' = 1, 'out' = 2, 'done' = 3),
    ts DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)), -- as in events; for done, when the command ended, its start if running
    started DateTime64(3, 'UTC') DEFAULT 0, -- done only
    call_id String CODEC(ZSTD(1)),
    message_id String CODEC(ZSTD(1)),
    who LowCardinality(String),
    sidechain Bool,
    bg Bool,                              -- cmd: run in background
    poll Bool,                            -- cmd: a poll of a running session
    running Bool,                         -- out: the command still runs; done: it has no end time (waitrec.Stored)
    session String CODEC(ZSTD(1)),        -- of a poll or of an output that still runs
    command String CODEC(ZSTD(3)),        -- cmd, done
    err_text String CODEC(ZSTD(3)),       -- out: the raw record of an error
    ts_ns UInt32 DEFAULT 0,               -- nanoseconds of ts past its millisecond
    started_ns UInt32 DEFAULT 0,          -- the same of started
    gen UInt64 DEFAULT 18446744073709551615, -- files.gen the row was written under; the default: by a loader that did not write it
    INDEX ts_mm ts TYPE minmax GRANULARITY 1
)
ENGINE = MergeTree
PARTITION BY (ver, toYYYYMM(ts))
ORDER BY (file_id, line, seq, rec)
TTL {wait_ttl}
SETTINGS index_granularity = 1024, non_replicated_deduplication_window = 10000, merge_with_ttl_timeout = 604800;

-- A row means wait_calls contains every parsed completion from line 1 through lines for this file generation.
CREATE TABLE IF NOT EXISTS {db}.wait_complete_files
(
    file_id UInt64,
    gen UInt64,
    lines UInt32,
    parser_ver UInt16,
    ver UInt64
)
ENGINE = ReplacingMergeTree(ver)
ORDER BY file_id;

ALTER TABLE {db}.wait_calls ADD COLUMN IF NOT EXISTS ts_ns UInt32 DEFAULT 0 AFTER err_text;
ALTER TABLE {db}.wait_calls ADD COLUMN IF NOT EXISTS started_ns UInt32 DEFAULT 0 AFTER ts_ns;
ALTER TABLE {db}.wait_calls ADD COLUMN IF NOT EXISTS gen UInt64 DEFAULT 18446744073709551615 AFTER started_ns;

CREATE MATERIALIZED VIEW IF NOT EXISTS {db}.replies_mv TO {db}.replies AS
SELECT ts, file_id, session, project, line, role, text, lowerUTF8(text) AS hay
FROM {db}.events
WHERE role IN ('user', 'ask') AND kind = 'claude';

CREATE TABLE IF NOT EXISTS {db}.usage
(
    file_id UInt64,
    ts DateTime64(3, 'UTC'),
    session String,
    project LowCardinality(String),
    model LowCardinality(String),
    reply_id String,
    request_id String,
    in_tok UInt64,
    out_tok UInt64,
    cache_read UInt64,
    cache_write UInt64,
    cache_write_5m UInt64,
    cache_write_1h UInt64,
    fast Bool,
    geo LowCardinality(String),
    line UInt32 DEFAULT 0,
    cwd LowCardinality(String) DEFAULT '',
    prompt_id String DEFAULT '',
    account LowCardinality(String) DEFAULT ''
)
ENGINE = ReplacingMergeTree(out_tok)
PARTITION BY toYYYYMM(ts)
ORDER BY (session, reply_id, request_id)
SETTINGS non_replicated_deduplication_window = 10000, max_bytes_to_merge_at_max_space_in_pool = 524288;

ALTER TABLE {db}.usage ADD COLUMN IF NOT EXISTS cache_write_5m UInt64 DEFAULT 0 AFTER cache_write;
ALTER TABLE {db}.usage ADD COLUMN IF NOT EXISTS cache_write_1h UInt64 DEFAULT 0 AFTER cache_write_5m;
ALTER TABLE {db}.usage ADD COLUMN IF NOT EXISTS fast Bool DEFAULT false AFTER cache_write_1h;
ALTER TABLE {db}.usage ADD COLUMN IF NOT EXISTS geo LowCardinality(String) DEFAULT '' AFTER fast;
ALTER TABLE {db}.usage MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 524288;
ALTER TABLE {db}.usage ADD COLUMN IF NOT EXISTS line UInt32 DEFAULT 0 AFTER geo;
ALTER TABLE {db}.usage ADD COLUMN IF NOT EXISTS cwd LowCardinality(String) DEFAULT '' AFTER line;
ALTER TABLE {db}.usage ADD COLUMN IF NOT EXISTS prompt_id String DEFAULT '' AFTER cwd;
ALTER TABLE {db}.usage ADD COLUMN IF NOT EXISTS account LowCardinality(String) DEFAULT '' AFTER prompt_id;

-- Refresh the view definition so new event fields and Codex token counts reach usage.
CREATE MATERIALIZED VIEW IF NOT EXISTS {db}.usage_mv TO {db}.usage AS
SELECT {usage_select}
FROM {db}.events
WHERE reply_id != '' OR request_id != '';
ALTER TABLE {db}.usage_mv MODIFY QUERY
SELECT {usage_select}
FROM {db}.events
WHERE reply_id != '' OR request_id != '';

-- The changes of usage as the rule of one row per (session, reply_id, request_id), the one with the most out_tok, gives
-- them (usagelog.go): a reader that keeps the seq it read takes only what came since. A row that takes back a change
-- carries the labels of the row it takes back. A row is kept 100 days from when it was written.
-- by_key sums the rows by key and labels for the next comparison; hourly is the hourly sum a reader starts from.
-- Rows of kind limit are the rate_limits of Codex token counts; their sums are 0.
CREATE TABLE IF NOT EXISTS {db}.usage_log
(
    seq UInt64,                           -- write order: rows of one insert share it, a later insert has a larger one
    at DateTime DEFAULT now(),            -- when the row was written
    kind LowCardinality(String),          -- usage | limit
    file_id UInt64,
    line UInt32,
    ts DateTime64(3, 'UTC'),              -- the reply's time
    session String,
    reply_id String,
    request_id String,
    model LowCardinality(String),
    fast Bool,
    geo LowCardinality(String),
    cwd LowCardinality(String),
    account LowCardinality(String),
    prompt_id String,
    d_in Int64,
    d_out Int64,
    d_cr Int64,
    d_cw Int64,
    d_cw5m Int64,
    d_cw1h Int64,
    used1 Float32 DEFAULT 0,              -- limit: percent of the primary window used, its length and reset
    win1 UInt32 DEFAULT 0,
    reset1 DateTime DEFAULT 0,
    used2 Float32 DEFAULT 0,              -- limit: the secondary window
    win2 UInt32 DEFAULT 0,
    reset2 DateTime DEFAULT 0,
    plan LowCardinality(String) DEFAULT '',
    PROJECTION by_key
    (
        SELECT session, reply_id, request_id, ts, file_id, line, model, fast, geo, cwd, account, prompt_id,
            sum(d_in), sum(d_out), sum(d_cr), sum(d_cw), sum(d_cw5m), sum(d_cw1h)
        GROUP BY session, reply_id, request_id, ts, file_id, line, model, fast, geo, cwd, account, prompt_id
    ),
    PROJECTION hourly
    (
        SELECT toStartOfHour(ts), file_id, session, cwd, model, fast, geo, account, prompt_id,
            sum(d_in), sum(d_out), sum(d_cr), sum(d_cw), sum(d_cw5m), sum(d_cw1h)
        GROUP BY toStartOfHour(ts), file_id, session, cwd, model, fast, geo, account, prompt_id
    )
)
ENGINE = MergeTree
ORDER BY seq
TTL at + INTERVAL 100 DAY DELETE
SETTINGS index_granularity = 1024, non_replicated_deduplication_window = 10000;

-- Files kept beside the transcripts (blobs.go), whole: tl restore writes them back. Another content at the same path is
-- another row; the one with the largest ver is the file as last seen. Rows of files gone from disk stay.
CREATE TABLE IF NOT EXISTS {db}.blobs
(
    path String,
    sha256 String,                        -- of data, in hex
    size UInt64,
    mtime DateTime64(3, 'UTC'),
    data String CODEC(ZSTD(3)),
    ver UInt64
)
ENGINE = ReplacingMergeTree(ver)
ORDER BY (path, sha256);

-- Transcripts whose lines were looked through for images to cut (images.go): one that has grown since is looked at again.
CREATE TABLE IF NOT EXISTS {db}.image_cuts
(
    file_id UInt64,
    ingested UInt64,                      -- files.ingested then
    lines Array(UInt32),                  -- the lines of raw with images to cut
    bytes UInt64,                         -- their size
    done UInt8,                           -- 1: cut, or none to cut
    ver UInt64
)
ENGINE = ReplacingMergeTree(ver)
ORDER BY file_id;

CREATE OR REPLACE VIEW {db}.usage_hourly AS
SELECT toStartOfHour(ts) AS hour, file_id, session, cwd, model, fast, geo, account, prompt_id,
    sum(d_in) AS d_in, sum(d_out) AS d_out, sum(d_cr) AS d_cr, sum(d_cw) AS d_cw, sum(d_cw5m) AS d_cw5m, sum(d_cw1h) AS d_cw1h
FROM {db}.usage_log
GROUP BY toStartOfHour(ts), file_id, session, cwd, model, fast, geo, account, prompt_id;
`

// usageSelect — the columns of usage as usage_mv and the rebuild of purge take them from events.
const usageSelect = "file_id, ts, usage_session AS session, project, model, reply_id, request_id, in_tok, out_tok, cache_read, " +
	"cache_write, cache_write_5m, cache_write_1h, fast, geo, line, cwd, prompt_id, account"

// statements splits the schema of database db into single statements: the HTTP interface takes one per query.
func statements(db string) []string {
	var out []string
	ddl := strings.NewReplacer("{db}", db, "{event_ttl}", eventTTL(), "{wait_ttl}", waitTTL(), "{usage_select}", usageSelect,
		"{line_kept}", lineKept("line_raw"), "{line_words}", transcriptdb.LineWordsSQL,
		"{line_pieces}", transcriptdb.LinePiecesSQL, "{pieces_built}", transcriptdb.LinePiecesBuilt).Replace(schema)
	for s := range strings.SplitSeq(ddl, ";\n") {
		var kept []string
		for l := range strings.SplitSeq(s, "\n") {
			if code, _, _ := strings.Cut(l, "--"); strings.TrimSpace(code) != "" {
				kept = append(kept, strings.TrimRight(code, " "))
			}
		}
		if len(kept) > 0 {
			out = append(out, strings.Join(kept, "\n"))
		}
	}
	return out
}
