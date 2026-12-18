package main

import (
	"io"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
)

type cachedWaitEvent struct {
	waitrec.Record
	Calls   []cachedShellCall
	Invalid bool
	// unparsed is the command the tracker parses for Calls when the call needs them; a reader that parses all
	// commands at once, leaves it empty.
	unparsed string
}

type cachedShellCall struct {
	Name       string
	Arg0       string
	HasArg     bool
	Background bool
	Loop       bool
	Reads      bool // a wrapper that reads files itself
}

func readWaitEventsFrom(path string, r io.Reader) ([]cachedWaitEvent, error) {
	var records []waitrec.Record
	var commandResults []transcript.CodexCommandResult
	addEvent := func(ev transcript.Event) {
		if record := waitrec.FromEvent(ev); waitrec.Keep(record) {
			records = append(records, record)
		}
	}
	var addResult func(transcript.CodexCommandResult)
	if waitrec.IsRollout(path) {
		addResult = func(result transcript.CodexCommandResult) { commandResults = append(commandResults, result) }
	}
	_, err := transcript.ReadReaderCalls(path, r, addEvent, addResult)
	if err != nil {
		return nil, err
	}
	return waitEventsOf(records, commandResults, parseWaitCalls), nil
}

// waitEventsOf are the wait events of one transcript: its kept records in the order of its lines, with its Codex
// command completions, none for other transcripts. parse gives the calls of a command; without it the tracker parses
// a command only when its call needs the calls.
func waitEventsOf(records []waitrec.Record, results []transcript.CodexCommandResult, parse func(string) ([]cachedShellCall, bool)) []cachedWaitEvent {
	events := make([]cachedWaitEvent, len(records))
	for i := range records {
		events[i].Record = records[i]
	}
	var matcher codexWaitMatcher
	if len(results) > 0 {
		matcher = matchCodexWaitResults(codexCallsFromCache(events), results)
	}
	for i := range events {
		event := &events[i]
		if command := matcher.applyCached(event); command != "" && parse == nil {
			event.unparsed = command
		} else if command != "" {
			event.Calls, event.Invalid = parse(command)
		}
	}
	return events
}
