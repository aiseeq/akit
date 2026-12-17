package main

import (
	"errors"
	"os"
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
