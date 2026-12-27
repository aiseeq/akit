package main

import (
	"context"
	"net/url"
	"strings"
	"time"
)

// mergeTimeout ends a merge whose answer does not come; one of 150 thousand rows takes seconds.
const mergeTimeout = 10 * time.Minute

// startFilesMerge merges files into one part beside the passes, so a slow or failed merge holds no lines back, and
// returns what ends the wait for it: a merge the server has goes on there. The merge cap of the table (ddl.go) keeps
// old versions of a file in parts of their own, and every FINAL reads them all; a load of the transcripts anew leaves
// one for each file. A merge at each start is enough: an ordinary day adds about a thousand. No setting of the table
// does this: under the cap min_age_to_force_merge_seconds joins only small parts, and by partition it waits for a time
// without inserts.
func (l *loader) startFilesMerge() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.mergeFiles(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

// mergeFiles asks the server for the merge and logs how it ended. optimize_skip_merged_partitions leaves a table of one
// merged part as it is: a loader that restarts over and over does not rewrite it. optimize_throw_if_noop makes any
// other merge the server did not do an error.
func (l *loader) mergeFiles(ctx context.Context) {
	started := time.Now()
	err := l.srv.post(ctx, "OPTIMIZE TABLE "+l.cfg.db+".files FINAL", nil,
		url.Values{"optimize_throw_if_noop": {"1"}, "optimize_skip_merged_partitions": {"1"}}, nil, mergeTimeout)
	switch {
	case ctx.Err() != nil: // the loader stops
	case err != nil:
		l.logf("merge of files failed, the next try is at the next start: %v", err)
	default:
		l.logf("files merged in %s", time.Since(started).Round(time.Millisecond))
		l.indexFiles(ctx)
	}
}

// indexFiles builds the index of versions in a table that was one merged part before it had the index: the merge
// leaves such a part as it is, and any other part has the index from its insert or its merge. It is the only skip index
// of files, so a part without bytes of one lacks it.
func (l *loader) indexFiles(ctx context.Context) {
	started := time.Now()
	lacking, err := l.srv.query(ctx, "SELECT count() FROM system.parts WHERE database = '"+l.cfg.db+
		"' AND table = 'files' AND active AND rows > 0 AND secondary_indices_compressed_bytes = 0", time.Minute)
	if err == nil {
		if strings.TrimSpace(string(lacking)) == "0" {
			return
		}
		err = l.srv.post(ctx, "ALTER TABLE "+l.cfg.db+".files MATERIALIZE INDEX ver_mm", nil, url.Values{"mutations_sync": {"1"}}, nil, mergeTimeout)
	}
	switch {
	case ctx.Err() != nil: // the loader stops; a build the server has goes on there
	case err != nil:
		l.logf("index of versions of files failed, the next try is at the next start: %v", err)
	default:
		l.logf("index of versions of files built in %s", time.Since(started).Round(time.Millisecond))
	}
}
