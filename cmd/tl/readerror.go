package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/aiseeq/akit/session"
	"github.com/aiseeq/akit/transcript"
)

// readError is an answer not given because something could not be read.
type readError struct{ error }

func (e readError) Unwrap() error { return e.error }

// failureCode tells an error of reading from a wrong call and from a session that does not exist.
func failureCode(err error) int {
	var read readError
	var path *os.PathError
	if errors.As(err, &read) || errors.As(err, &path) && !errors.Is(path, os.ErrNotExist) {
		return exitRead
	}
	return exitUsage
}

// searchError is the error of a search for a session by its name or id: a session is not found for certain only when
// all the places it is looked for in were read. The places are read again here and not in every search: an answer that
// is found needs none of it.
func searchError(arg, home string, err error) error {
	arg = transcript.RefName(arg, home)
	if strings.HasSuffix(arg, ".jsonl") || strings.ContainsRune(arg, filepath.Separator) {
		return err
	}
	patterns, roots := namedPatterns(home)
	if roots != nil {
		return readError{fmt.Errorf("%w; %w", err, roots)}
	}
	if _, registry := session.ForHome(home).List(); registry != nil {
		return readError{fmt.Errorf("%w; the registry of live sessions: %w", err, registry)}
	}
	if folder := unreadFolder(patterns); folder != nil {
		return readError{fmt.Errorf("%w; %w", err, folder)}
	}
	return err
}

// refError is the error of reading an event of a session: an event of a session that is there was not read.
func refError(ref eventRef, home string, err error) error {
	id := transcript.RefName(ref.id, home)
	if strings.HasPrefix(id, idPrefix) { // ResolveEventRef would take a second prefix off
		return err
	}
	if _, _, missing := transcript.ResolveEventRef(fmt.Sprintf("%s:%d", id, ref.line), transcript.EventRootsForHome(home)); missing == nil {
		return readError{err}
	}
	return searchError(ref.id, home, err)
}

// namedPatterns are the transcripts among which a session is looked for by its name or id.
func namedPatterns(home string) ([]string, error) {
	return withCodexRoots(transcriptPatterns(home), home)
}

// allPatterns are the transcripts --all chooses from.
func allPatterns(opts options, home string) ([]string, error) {
	patterns := transcript.SourcePatterns(home, opts.codex, !opts.noSubagents)
	if !opts.codexExt {
		return patterns, nil
	}
	return withCodexRoots(patterns, home)
}

func withCodexRoots(patterns []string, home string) ([]string, error) {
	roots, err := transcript.CodexRoots(home)
	for _, root := range roots {
		patterns = append(patterns, transcript.CodexRolloutPattern(root))
	}
	return patterns, err
}

// unreadFolder is the error of the first folder with transcripts that cannot be read: filepath.Glob, which lists the
// transcripts, passes over such a folder in silence.
func unreadFolder(patterns []string) error {
	for _, pattern := range patterns {
		if err := unreadByGlob(pattern); err != nil {
			return err
		}
	}
	return nil
}

// unreadByGlob reads the folders filepath.Glob reads for the pattern and returns the first error.
func unreadByGlob(pattern string) error {
	folders := []string{""}
	for part := range strings.SplitSeq(pattern, string(filepath.Separator)) {
		var next []string
		for _, folder := range folders {
			if !strings.ContainsAny(part, `*?[\`) {
				next = append(next, folder+part+string(filepath.Separator))
				continue
			}
			entries, err := os.ReadDir(folder)
			if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return fmt.Errorf("transcripts not searched: %w", err)
			}
			for _, entry := range entries {
				ok, err := filepath.Match(part, entry.Name())
				if err != nil {
					return fmt.Errorf("transcripts not searched: pattern %s: %w", pattern, err)
				}
				if ok && !entry.Type().IsRegular() {
					next = append(next, folder+entry.Name()+string(filepath.Separator))
				}
			}
		}
		folders = next
	}
	return nil
}
