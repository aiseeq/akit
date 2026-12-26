package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

// A table event_lines made before the index of pairs was in the schema gets it by ALTER, and only the rows that come
// after that. The passes build it for the others: a partition, which is a week, at a time, as the server would take the
// parts of all of them at once with a gigabyte of memory for each. The comment of the table tells tl that every row is
// in the index.

const (
	pairPoll    = 10 * time.Second // between looks at a build that runs
	pairRest    = 5 * time.Minute  // after an error: the rest of the loader does not need the index
	pairTimeout = time.Minute
)

type pairBuild struct {
	checked, done bool
	next          time.Time       // no look before it
	asked         map[string]bool // weeks built in this run: a part that still lacks pairs has none
	building      string          // the week the server may be at
}

// buildPairs takes the next step of the build and leaves the errors to the log.
func (l *loader) buildPairs() {
	p := &l.pairs
	if p.done || l.now().Before(p.next) {
		return
	}
	p.next = l.now().Add(pairPoll)
	if err := l.pairStep(); err != nil {
		p.next = l.now().Add(pairRest)
		l.logf("event_lines: index of pairs: %v", err)
	}
}

func (l *loader) pairStep() error {
	p := &l.pairs
	if err := l.checkPairs(); err != nil || p.done {
		return err
	}
	running, err := l.pairQuery("SELECT mutation_id, latest_fail_reason FROM system.mutations WHERE " + l.pairMutations())
	if err != nil {
		return err
	}
	if len(running) > 0 {
		if reason := running[0][1]; reason != "" {
			return fmt.Errorf("the server tries again after: %s", shorten(reason, 300))
		}
		return nil
	}
	p.building = ""
	lacking, err := l.pairQuery(fmt.Sprintf("SELECT DISTINCT partition_id FROM system.parts WHERE database = '%[1]s' AND table = 'event_lines' AND active AND rows > 0 AND "+
		"name NOT IN (SELECT part_name FROM mergeTreeTextIndex(%[1]s, event_lines, pair)) ORDER BY partition_id DESC", l.cfg.db))
	if err != nil {
		return err
	}
	for i, row := range lacking {
		week := row[0]
		if p.asked[week] {
			continue
		}
		p.building = week // before the statement: it may be done though its answer is lost
		if _, err := l.pairQuery(fmt.Sprintf("ALTER TABLE %s.event_lines MATERIALIZE INDEX pair IN PARTITION ID '%s'", l.cfg.db, week)); err != nil {
			return err
		}
		p.asked[week] = true
		l.logf("event_lines: index of pairs: building the week %s, %d more to go", week, len(lacking)-i-1)
		return nil
	}
	if _, err := l.pairQuery(fmt.Sprintf("ALTER TABLE %s.event_lines MODIFY COMMENT '%s'", l.cfg.db, transcriptdb.LinePairsBuilt)); err != nil {
		return err
	}
	p.done = true
	l.logf("event_lines: index of pairs: built")
	return nil
}

// checkPairs reads once whether the index is built. A build that an earlier run began may go on.
func (l *loader) checkPairs() error {
	p := &l.pairs
	if p.checked {
		return nil
	}
	rows, err := l.pairQuery(fmt.Sprintf("SELECT comment = '%s' FROM system.tables WHERE database = '%s' AND name = 'event_lines'", transcriptdb.LinePairsBuilt, l.cfg.db))
	if err != nil {
		return err
	}
	p.checked, p.done, p.asked = true, len(rows) == 1 && rows[0][0] == "1", map[string]bool{}
	if !p.done {
		p.building = "of an earlier run"
	}
	return nil
}

// stopPairs ends the build of a week before rows of event_lines are deleted: a delete waits for the mutations before
// it, for a quarter of an hour, and no new line would come into the tables. The week is built again later.
func (l *loader) stopPairs() {
	p := &l.pairs
	if err := l.checkPairs(); err != nil {
		l.logf("event_lines: index of pairs: %v", err)
		return
	}
	if p.building == "" {
		return
	}
	if _, err := l.pairQuery("KILL MUTATION WHERE " + l.pairMutations() + " SYNC"); err != nil {
		l.logf("event_lines: index of pairs: %v", err)
		return
	}
	delete(p.asked, p.building)
	p.building = ""
	p.next = l.now().Add(pairPoll)
}

func (l *loader) pairMutations() string {
	return fmt.Sprintf("database = '%s' AND table = 'event_lines' AND NOT is_done AND command LIKE '%%MATERIALIZE INDEX pair%%'", l.cfg.db)
}

func (l *loader) pairQuery(q string) ([][]string, error) {
	if strings.HasPrefix(q, "SELECT") {
		q += " FORMAT TabSeparated"
	}
	data, err := l.srv.query(context.Background(), q, pairTimeout)
	if err != nil {
		return nil, err
	}
	return tsvRows(data), nil
}
