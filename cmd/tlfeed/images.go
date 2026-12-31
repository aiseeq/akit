package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/pause"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// The images tools returned are most of raw and of no use once nobody goes on with the session. With --cut-images, at
// night, those of transcripts written last so long ago and gone from the disk are cut: a small picture that says so stands
// in place of each, and spaces at the end of the line keep its length. So the line is JSON as before, the offsets hold, and a
// transcript that tl restore brings back has the size and the end the loader knows it by. The images of the user stay; in
// Codex transcripts, those of worker tasks, all go: an agent attached them.
// The table image_cuts has the lines to cut of every transcript looked at.

const (
	cutLookBytes = 1 << 30 // the size of the transcripts of one look for images
	cutFiles     = 5000    // transcripts of one mutation: the statement lists them, up to max_query_size
	cutTimeout   = 3 * time.Hour
	cutMemory    = 1536 << 20 // bytes the server may take for a look at lines
)

var (
	cutLookFiles = 2000 // transcripts of one look
	// cutLeast is the size of the lines worth a mutation: it writes the column raw of each part it touches anew.
	cutLeast int64 = 2 << 30
)

// The pictures that stand for a cut image, 208×48, say "Old image, deleted from the log to save space": a model that
// goes on with the session sees them, and one that saw a blank picture took its own words about the image for a mistake.
const (
	notePNG  = "iVBORw0KGgoAAAANSUhEUgAAANAAAAAwAQAAAABIm8lbAAABqUlEQVR42t2UsUsbcRTHP/dL2lxNq0EkWBAbqlPp4B9QmxszdHBwSLfg0LHgUJDWcgd2OOgSnJyCo4NQhw7n5AUiZOjsIA4xHq1IkfPU5FK8+3VIciRGBxehfcvjx/e9933vfR8/RXKbCf5pqFKUhJ1XLTCwucJrQ3uFnshY2zXa0PQNZdUul4N3tNjaNgj0DCM5swj79V0EcMLjROPTik2gbfHWernB6mlymDgwCvGn/rKKyI7KYrWa492xp0YsZ7QMkBlSmKCmehpokrBBcfFZvjayetPIB/4p0Lz6smOEZbe8xCsLGAbBi6E0R0bywWebmD0zt6b+yAOXgOzajtRln0V7uDAGyLoxvh72J0nlXi/KtcGBSOlrWeN3Lrjq1OHMM85ntSA76aYwc2alAgjeN5Lw8ANPyoWg9I08339vptPtgtMetB5BqDH1XBaJ56qO0+GqR6emZ9wUc5ii0oGeRVCpZvjMY/F6oMOyAoyjhd3mRwgTTRD2H1k7XEKzrIlJQCA4J/bxK0p2PbZQYI03Y/mTn7169Uis96v86/ZFDQ3qr/yn/8ZfTjvMWp2ih8wAAAAASUVORK5CYII="
	noteJPEG = "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAEMuMjoyKkM6NjpLR0NPZKZsZFxcZMySmnmm8dT++u3U6eX//////////+Xp////////////////////////////wAALCAAwANABAREA/8QAGAABAQEBAQAAAAAAAAAAAAAAAAIBAwT/xAArEAACAgICAQIHAAEFAAAAAAABAgARAxIhMUETIgQyUWFxgaHRFCMkQvD/2gAIAQEAAD8A98RERERERERERERERERPKVGrZK94yUG8/NU6qqr8S2oAtQTXnkyM7OyZguuqqQb7PE9A6E5Z7pOiNxd/mZkyOuXVda9vY+pMk5n1QgqCRZGpP8Er1WdcWgALi+eaknO9KKAYsw+UmqP0E64nLoCwo/ipcjKzKFC1sxoXOQdsYzsQCwYdfgSsbHLsmRQy8c6kA/oxhbT4RWrhVuZjy5HauORYOhAB/fc34YPqdmUjZuh5s/eTjzs7Lx7W8anj99TNnc4XbXVnsAdjgz0zzsGb4oBsakAWLbrnvrudA7tlZRqFUjk/iS+RwchULrjHN9ni5LZsmza60CQLH2ud1Oyg/UXNnM4VLXs1XtrfFyjjBcOCQRxx5El8CuW9zAMKIB7nToSMmP1K97LXNCv8QcQJskk8fySMAFaswoVwexMfEVTGEDHTgEEX/eITD/trsSrAk2DyLMvTXEVGxNHzyZuNSuNVY2QOTGRA4AJIo2CPEkYV1dSWO5skmUiaEkszE+TMXEFUrZKnwfEJi0N7M1ChZ6hMejEhmo2dfExcIUimah0t8CYuBVKnZqU2BfAnWZqN9/NVCqFZmHbdyHwq5J2YBvmAPBg4VJJs8kn+VLAoADxNnEZX9dl9NqAH045PPcJmokMGI3K7VwOeJT5ghI1YhfmIHU6TnlLK+MhiAWoihXma+UK2oVmNXS+BM9ZfbqGaxtwOhKRw6K46YXzIz5GxqNVJsjkV9ZRyaoGZWBJoL5mo4cHggg0QexDuEWyCbNADzMGT2FirCvFczPWADFlZStWD9PrK9RQzA/8AUWTMTKGYDVlJFi/Muc0yhyKVqPTVwZiZ1cr7WAbokcTRlBYAqy3wCR3HrDatWq9dq4uDmUNWrVdbVxc6RETmVcZt11IIANmq/wDXMOJvTZbFl9v7cnJgLZGYLjbbyw5E7yMqswUrVqb58yWXJvumtlaIJnM/8cr71+TU7cdfT/E64AVwYwRRCiblQulCrsEX9jcx1d1U+0Opur4m41ZSzPWzG6HQjKpZKAU/ZujIGJ/RZLAJPAskAfS+5mPBTPaoqsoFL+5uPEwxMrkFn4JH4qMOEowJTGtCrUcmdpxXE4yhqVRfOpPu/UjArsmK9dV5+5mpgYOjEJamy3lu5YTIrEKV1LbX5/Ej/TkZCdcZBbbYjmeiIiIiIiIiIiIiIiIiIiJ//9k="
)

// An image is a string of base64 of its own, as it is or a data URL; the least length is above that of the notes.
const (
	pngImage  = `"(data:image/[a-z]+;base64,)?iVBORw0KGgo[A-Za-z0-9+/]{1000}[A-Za-z0-9+/]{1000,}=*"`
	jpegImage = `"(data:image/[a-z]+;base64,)?/9j/[A-Za-z0-9+/]{1000}[A-Za-z0-9+/]{1000,}=*"`
)

// cutSQL is the SQL of a line without its images, as long as before. repeat takes up to a million times.
func cutSQL(line string) string {
	replace := func(in, image, note string) string {
		return fmt.Sprintf("replaceRegexpAll(%s, %s, %s)", in, transcriptdb.Quote(image), transcriptdb.Quote(`"\1`+note+`"`))
	}
	return fmt.Sprintf("concat(%s AS short, repeat(repeat(' ', 1000), intDiv(length(%[2]s) - length(short), 1000)), repeat(' ', (length(%[2]s) - length(short)) %% 1000))",
		replace(replace(line, pngImage, notePNG), jpegImage, noteJPEG), line)
}

// codexRecord is how a record of Codex begins. Its lines reach hundreds of megabytes, and the server takes six times
// the length of a line to read it as JSON.
const codexRecord = `^\{"timestamp":"[^"]*",("ordinal":[0-9]+,)?"type":"[a-z_]+","payload":`

// cutWhere is the SQL condition of a line with images to cut: a record of Codex, whose sessions here are those of
// worker tasks, or one of Claude Code with the result of a tool and no image of the user beside it.
func cutWhere(line string) string {
	return fmt.Sprintf(`length(%[1]s) > 1000 AND multiSearchAny(%[1]s, ['"iVBORw0KGgo', '"/9j/', ';base64,']) AND match(%[1]s, %[2]s) AND `+
		`if(match(%[1]s, %[3]s), 1, position(%[1]s, '"tool_result"') > 0 AND JSONExtractString(%[1]s, 'type') IN ('user', 'api-request-blob') AND `+
		`NOT arrayExists(x -> JSONExtractString(x, 'type') = 'image', JSONExtractArrayRaw(%[1]s, 'message', 'content')))`,
		line, transcriptdb.Quote(pngImage+"|"+jpegImage), transcriptdb.Quote(codexRecord))
}

type imageCutter struct {
	srv      *server
	db, home string
	after    time.Duration // since the last write of the transcript
	held     string        // a folder with copies that may come back: <held>/<any>/<path from home>
	now      func() time.Time
	logf     func(string, ...any)
	wait     time.Duration // for the answer to a SELECT
	next     time.Time     // no run before it
}

// startImageCut cuts images beside the passes, once a night, until the returned stop is called.
func (l *loader) startImageCut() (stop func()) {
	if l.cfg.cutImages == 0 {
		return func() {}
	}
	c := imageCutter{srv: l.srv, db: l.cfg.db, home: l.cfg.home, after: l.cfg.cutImages, held: l.cfg.held, wait: 30 * time.Minute, now: l.now, logf: l.logf}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.nightly(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (c *imageCutter) nightly(ctx context.Context) {
	c.tick(ctx)
	for pause.For(ctx, 10*time.Minute) == nil {
		c.tick(ctx)
	}
}

// tick is one run a night, tried again in an hour when it fails: the server may have been short of memory.
func (c *imageCutter) tick(ctx context.Context) {
	now := c.now()
	if now.Hour() < 2 || now.Hour() >= 6 || now.Before(c.next) {
		return
	}
	c.next = now.Add(12 * time.Hour)
	if err := c.run(ctx); err != nil && ctx.Err() == nil {
		c.next = c.now().Add(time.Hour)
		c.logf("cut images: %v", err)
	}
}

// run looks for images in the transcripts not looked at yet and cuts those found, when there are enough of them; also
// when a look failed.
func (c *imageCutter) run(ctx context.Context) error {
	err := c.look(ctx)
	if err != nil {
		err = fmt.Errorf("look for them: %w", err)
	}
	if ctx.Err() != nil {
		return err
	}
	return errors.Join(err, c.cut(ctx))
}

// cutFile is a transcript of the table files.
type cutFile struct {
	id, path string
	ingested uint64
	found    []string // the lines with images to cut
	bytes    uint64   // of these lines
}

func (c *imageCutter) look(ctx context.Context) error {
	rows, err := c.rows(ctx, 1000, fmt.Sprintf("SELECT file_id, path, ingested FROM %[1]s.files FINAL WHERE kind != %[2]s AND dirty = 0 AND ingested > 0 AND mtime < toDateTime(%[3]d) "+
		"AND (file_id, ingested) NOT IN (SELECT file_id, ingested FROM %[1]s.image_cuts FINAL) ORDER BY file_id", c.db, transcriptdb.Quote(transcriptdb.KindCodexExt), c.now().Add(-c.after).Unix()))
	if err != nil {
		return err
	}
	gone, err := c.gone(rows)
	if err != nil {
		return err
	}
	looks, failed := 0, 0
	for len(gone) > 0 {
		n, size := 0, uint64(0)
		for n < min(len(gone), cutLookFiles) && (n == 0 || size+gone[n].ingested <= cutLookBytes) {
			size += gone[n].ingested
			n++
		}
		e := c.lookIn(ctx, gone[:n])
		if e != nil {
			if ctx.Err() != nil {
				return e
			}
			failed++
			if err == nil {
				err = e
			}
		}
		looks++
		gone = gone[n:]
		if errors.Is(e, context.DeadlineExceeded) { // a server that hangs would take as long over each of the rest
			break
		}
	}
	if err != nil {
		return fmt.Errorf("%d of %d failed, the first: %w", failed, looks, err)
	}
	return nil
}

// lookIn takes the lines one by one: a few of the longest at once are more than the server has memory for.
func (c *imageCutter) lookIn(ctx context.Context, files []cutFile) error {
	byID := make(map[string]*cutFile, len(files))
	for i := range files {
		byID[files[i].id] = &files[i]
	}
	rows, err := c.rows(ctx, 1, fmt.Sprintf("SELECT file_id, line, length(raw), off FROM %s.raw WHERE file_id IN (%s) AND %s ORDER BY file_id, line",
		c.db, ids(files), cutWhere("raw")))
	if err != nil {
		return err
	}
	for _, r := range rows {
		p := &fields{row: r}
		f, size, off := byID[r[0]], p.uint(2), p.uint(3)
		if p.err != nil || f == nil {
			return fmt.Errorf("line %q: %w", r, errors.Join(p.err, errors.New("not asked for")))
		}
		// The loader knows a file by the sum of its end, so the lines there stay.
		if off+size+tailBytes <= f.ingested {
			f.found, f.bytes = append(f.found, r[1]), f.bytes+size
		}
	}
	var b strings.Builder
	for _, f := range files {
		done := 0
		if len(f.found) == 0 {
			done = 1
		}
		fmt.Fprintf(&b, "%s\t%d\t[%s]\t%d\t%d\t%d\n", f.id, f.ingested, strings.Join(f.found, ","), f.bytes, done, c.now().UnixMilli())
	}
	return c.srv.post(ctx, fmt.Sprintf("INSERT INTO %s.image_cuts (file_id, ingested, lines, bytes, done, ver) FORMAT TabSeparated", c.db),
		strings.NewReader(b.String()), url.Values{"async_insert": {"0"}}, nil, time.Minute)
}

func (c *imageCutter) cut(ctx context.Context) error {
	rows, err := c.rows(ctx, 1000, fmt.Sprintf("SELECT f.file_id, f.path, f.ingested, c.bytes FROM (SELECT * FROM %[1]s.files FINAL) AS f "+
		"INNER JOIN (SELECT * FROM %[1]s.image_cuts FINAL WHERE done = 0) AS c ON f.file_id = c.file_id AND f.ingested = c.ingested ORDER BY f.file_id", c.db))
	if err != nil {
		return err
	}
	files, err := c.gone(rows)
	if err != nil {
		return err
	}
	size := int64(0)
	for _, f := range files {
		size += int64(f.bytes)
	}
	if size < cutLeast {
		return nil
	}
	started, all := time.Now(), len(files)
	for len(files) > 0 {
		n := min(len(files), cutFiles)
		if err := c.cutIn(ctx, ids(files[:n])); err != nil {
			return err
		}
		files = files[n:]
	}
	c.logf("cut images: %d transcripts, %d MiB of lines, in %s", all, size>>20, time.Since(started).Round(time.Second))
	return nil
}

// cutIn cuts the images of transcripts. A mutation the server cannot do would be tried again for ever and hold every
// later one, so it is ended; one that runs when the loader stops goes on, and the next finds nothing left to write.
func (c *imageCutter) cutIn(ctx context.Context, ids string) error {
	pending := fmt.Sprintf("%s.image_cuts FINAL WHERE done = 0 AND file_id IN (%s)", c.db, ids)
	err := c.srv.post(ctx, fmt.Sprintf("ALTER TABLE %s.raw UPDATE raw = %s WHERE (file_id, line) IN (SELECT file_id, arrayJoin(lines) FROM %s) AND %s", c.db, cutSQL("raw"), pending, cutWhere("raw")),
		nil, url.Values{"mutations_sync": {"1"}}, nil, cutTimeout)
	if err != nil && ctx.Err() == nil {
		_, kerr := c.srv.query(ctx, stopImageCut(c.db), time.Minute)
		return errors.Join(err, kerr)
	}
	if err != nil {
		return err
	}
	return c.srv.post(ctx, fmt.Sprintf("INSERT INTO %s.image_cuts SELECT file_id, ingested, lines, bytes, 1, ver + 1 FROM %s", c.db, pending),
		nil, url.Values{"async_insert": {"0"}}, nil, time.Minute)
}

// stopImageCut ends a mutation of cutIn. A delete of rows of raw waits for the mutations before it, and no new line would
// come into the tables meanwhile; the images are cut another night.
func stopImageCut(db string) string {
	return fmt.Sprintf("KILL MUTATION WHERE database = '%s' AND table = 'raw' AND NOT is_done AND command LIKE '%%image_cuts%%' SYNC", db)
}

// gone keeps the transcripts that are not on the disk and will not come back to it as they were.
func (c *imageCutter) gone(rows [][]string) ([]cutFile, error) {
	var out []cutFile
	for _, r := range rows {
		p := &fields{row: r}
		f := cutFile{id: r[0], path: r[1], ingested: p.uint(2)}
		if len(r) > 3 {
			f.bytes = p.uint(3)
		}
		if p.err != nil {
			return nil, fmt.Errorf("files: %w", p.err)
		}
		if !exists(f.path) {
			out = append(out, f)
		}
	}
	held, err := c.heldPaths()
	if err != nil {
		return nil, err
	}
	// looked at before and after the walk: a file may go from the disk to held meanwhile, or back
	return slices.DeleteFunc(out, func(f cutFile) bool { return held[f.path] || exists(f.path) }), nil
}

// heldPaths is where the files below held came from. What disappears during the walk went back there or is deleted.
func (c *imageCutter) heldPaths() (map[string]bool, error) {
	out := map[string]bool{}
	if c.held == "" {
		return out, nil
	}
	err := filepath.WalkDir(c.held, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(c.held, path)
		if _, from, ok := strings.Cut(rel, string(filepath.Separator)); ok {
			out[filepath.Join(c.home, from)] = true
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("--held: %w", err)
	}
	return out, nil
}

// exists: a path that cannot be looked at may be there.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func ids(files []cutFile) string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.id
	}
	return strings.Join(out, ",")
}

// rows runs a SELECT that reads so many rows at once.
func (c *imageCutter) rows(ctx context.Context, block int, q string) ([][]string, error) {
	return c.srv.selectTSV(ctx, q, c.wait,
		url.Values{"max_threads": {"1"}, "max_block_size": {strconv.Itoa(block)}, "max_memory_usage": {strconv.Itoa(cutMemory)}})
}
