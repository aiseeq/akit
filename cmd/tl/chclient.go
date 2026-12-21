package main

import (
	"net/http"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

// Compatibility names keep tl's call sites and tests stable; the implementation lives in transcriptdb.
type chClient = transcriptdb.Client
type chQuery = transcriptdb.Query
type chServerError = transcriptdb.ServerError

var errUnavailable = transcriptdb.ErrUnavailable

// newCHClientFromEnv and newCHClient tag the queries of tl with its name in log_comment.
func newCHClientFromEnv() (*chClient, error)         { return tlNamed(transcriptdb.NewFromEnv()) }
func newCHClient(base, db string) (*chClient, error) { return tlNamed(transcriptdb.New(base, db)) }

func tlNamed(c *chClient, err error) (*chClient, error) {
	if err != nil {
		return nil, err
	}
	slots, err := newDBSlots()
	if err != nil {
		return nil, err
	}
	c = c.WithTool("tl").WithQueryAdmission(slots.admit)
	if chTransport != nil {
		c = c.WithTransport(chTransport)
	}
	return c, nil
}

// chTransport replaces the network of the database client in tests; nil is the network.
var chTransport http.RoundTripper

var (
	chString    = transcriptdb.String
	chStrings   = transcriptdb.Strings
	chUints     = transcriptdb.Uints
	chTime      = transcriptdb.Time
	tsvEscape   = transcriptdb.TSVEscape
	tsvUnescape = transcriptdb.TSVUnescape
)
