package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

// A table event_lines made before the index of pieces was in the schema gets it by ALTER, and only the rows that come
// after that. The passes build it for the others: a partition, which is a week, at a time, as the server would take the
// parts of all of them at once with a gigabyte of memory for each. The comment of the table tells tl that every row is
// in the index.

const (
	piecePoll    = 10 * time.Second // between looks at a build that runs
	pieceRest    = 5 * time.Minute  // after an error: the rest of the loader does not need the index
	pieceTimeout = time.Minute
)

type pieceBuild struct {
	checked, done bool
	next          time.Time       // no look before it
	asked         map[string]bool // weeks built in this run: a part that still lacks pairs has none
	building      string          // the week the server may be at
}

// buildPieces takes the next step of the build and leaves the errors to the log.
func (l *loader) buildPieces() {
	p := &l.pieces
	if p.done || l.now().Before(p.next) {
		return
	}
	p.next = l.now().Add(piecePoll)
	if err := l.pieceStep(); err != nil {
		p.next = l.now().Add(pieceRest)
		l.logf("event_lines: index of pieces: %v", err)
	}
}

func (l *loader) pieceStep() error {
	p := &l.pieces
	if err := l.checkPieces(); err != nil || p.done {
		return err
	}
	running, err := l.pieceQuery("SELECT mutation_id, latest_fail_reason FROM system.mutations WHERE " + l.pieceMutations())
	if err != nil {
		return err
	}
	if len(running) > 0 {
		if reason := running[0][1]; reason != "" {
			return fmt.Errorf("the server tries again after: %s", shorten(reason, 300))
		}
		return nil
	}
	if err := l.checkBuilt(); err != nil {
		return err
	}
	lacking, err := l.pieceQuery(fmt.Sprintf("SELECT DISTINCT partition_id FROM system.parts WHERE database = '%[1]s' AND table = 'event_lines' AND active AND rows > 0 AND "+
		"name NOT IN (SELECT part_name FROM mergeTreeTextIndex(%[1]s, event_lines, piece)) ORDER BY partition_id DESC", l.cfg.db))
	if err != nil {
		return err
	}
	for i, row := range lacking {
		week := row[0]
		if p.asked[week] {
			continue
		}
		p.building = week // before the statement: it may be done though its answer is lost
		if _, err := l.pieceQuery(fmt.Sprintf("ALTER TABLE %s.event_lines MATERIALIZE INDEX piece IN PARTITION ID '%s'", l.cfg.db, week)); err != nil {
			return err
		}
		p.asked[week] = true
		l.logf("event_lines: index of pieces: building the week %s, %d more to go", week, len(lacking)-i-1)
		return nil
	}
	if _, err := l.pieceQuery(fmt.Sprintf("ALTER TABLE %s.event_lines MODIFY COMMENT '%s'", l.cfg.db, transcriptdb.LinePiecesBuilt)); err != nil {
		return err
	}
	p.done = true
	l.logf("event_lines: index of pieces: built")
	return nil
}

// checkBuilt forgets the week that was built unless the server says that it is: a build that somebody ended, this loader
// with it when the answer to its KILL was lost, is not among the mutations any more, and the week is asked for again.
func (l *loader) checkBuilt() error {
	p := &l.pieces
	if p.asked[p.building] {
		done, err := l.pieceQuery(fmt.Sprintf("SELECT count() FROM system.mutations WHERE database = '%s' AND table = 'event_lines' AND is_done AND command LIKE '%%MATERIALIZE INDEX piece%%\\'%s\\'%%'", l.cfg.db, p.building))
		if err != nil {
			return err
		}
		if len(done) != 1 || done[0][0] == "0" {
			delete(p.asked, p.building)
		}
	}
	p.building = ""
	return nil
}

// checkPieces reads once whether the index is built. A build that an earlier run began may go on.
func (l *loader) checkPieces() error {
	p := &l.pieces
	if p.checked {
		return nil
	}
	rows, err := l.pieceQuery(fmt.Sprintf("SELECT comment = '%s' FROM system.tables WHERE database = '%s' AND name = 'event_lines'", transcriptdb.LinePiecesBuilt, l.cfg.db))
	if err != nil {
		return err
	}
	p.checked, p.done, p.asked = true, len(rows) == 1 && rows[0][0] == "1", map[string]bool{}
	if !p.done {
		p.building = "of an earlier run"
	}
	return nil
}

// stopPieces ends the build of a week before rows of event_lines are deleted: a delete waits for the mutations before
// it, for a quarter of an hour, and no new line would come into the tables. The week is built again later.
func (l *loader) stopPieces() {
	p := &l.pieces
	if err := l.checkPieces(); err != nil {
		l.logf("event_lines: index of pieces: %v", err)
		return
	}
	if p.building == "" {
		return
	}
	if _, err := l.pieceQuery("KILL MUTATION WHERE " + l.pieceMutations() + " SYNC"); err != nil {
		l.logf("event_lines: index of pieces: %v", err)
		return
	}
	delete(p.asked, p.building)
	p.building = ""
	p.next = l.now().Add(piecePoll)
}

func (l *loader) pieceMutations() string {
	return fmt.Sprintf("database = '%s' AND table = 'event_lines' AND NOT is_done AND command LIKE '%%MATERIALIZE INDEX piece%%'", l.cfg.db)
}

func (l *loader) pieceQuery(q string) ([][]string, error) {
	if strings.HasPrefix(q, "SELECT") {
		q += " FORMAT TabSeparated"
	}
	data, err := l.srv.query(context.Background(), q, pieceTimeout)
	if err != nil {
		return nil, err
	}
	return tsvRows(data), nil
}
