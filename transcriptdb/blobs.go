package transcriptdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"strconv"
)

// Blob is a file the database holds whole: a large tool result or the metadata of a subagent, which Claude Code keeps
// beside its transcripts.
type Blob struct {
	Path   string
	Size   uint64
	SHA256 string // of the content, in hex
}

// Blobs gives the newest version of every file whose path starts with prefix, by path. Files gone from disk are among
// them.
func (c *Client) Blobs(ctx context.Context, prefix string) ([]Blob, error) {
	rows, err := c.SelectTSV(ctx, Query{Name: "blobs", SQL: "SELECT path, argMax(size, ver), argMax(sha256, ver) FROM " + c.db +
		".blobs WHERE startsWith(path, {prefix:String}) GROUP BY path ORDER BY path", Params: map[string]string{"prefix": String(prefix)}})
	if err != nil {
		return nil, sourceErr("blobs: %w", err)
	}
	out := make([]Blob, len(rows))
	for i, r := range rows {
		if len(r) != 3 {
			return nil, sourceErr("blobs: %d fields in a row, want 3", len(r))
		}
		size, err := strconv.ParseUint(r[1], 10, 64)
		if err != nil {
			return nil, sourceErr("blobs: size of %s: %w", r[0], err)
		}
		out[i] = Blob{Path: r[0], Size: size, SHA256: r[2]}
	}
	return out, nil
}

// OpenBlob is the content of a file of Blobs. The stream checks it: other bytes than those of SHA256 end it with a
// SourceError, not EOF.
func (c *Client) OpenBlob(ctx context.Context, b Blob) (io.ReadCloser, error) {
	//nolint:http-body-close // glint#http-body-close-owner-struct-1227: blobReader.Close closes the body
	resp, err := c.post(ctx, Query{Name: "blob", SQL: "SELECT data FROM " + c.db +
		".blobs WHERE path = {path:String} AND sha256 = {sum:String} LIMIT 1 FORMAT RawBLOB",
		Params: map[string]string{"path": String(b.Path), "sum": String(b.SHA256)}})
	if errors.Is(err, io.EOF) { // the connection was closed: not the end of the file
		return nil, sourceErr("file %s: %w: %s", b.Path, ErrUnavailable, err)
	}
	if err != nil {
		return nil, sourceErr("file %s: %w", b.Path, err)
	}
	return &blobReader{body: resp.Body, blob: b, sum: sha256.New()}, nil
}

type blobReader struct {
	body io.ReadCloser
	blob Blob
	sum  hash.Hash
}

func (r *blobReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	r.sum.Write(p[:n])
	switch {
	case errors.Is(err, io.EOF):
		if got := hex.EncodeToString(r.sum.Sum(nil)); got != r.blob.SHA256 {
			return n, sourceErr("file %s: the database gave other bytes than it stored: sha256 %s, want %s", r.blob.Path, got, r.blob.SHA256)
		}
		return n, io.EOF
	case err != nil:
		return n, sourceErr("file %s: answer cut: %w", r.blob.Path, err)
	}
	return n, nil
}

func (r *blobReader) Close() error { return r.body.Close() }
