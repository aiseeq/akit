package transcriptdb

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBlobs(t *testing.T) {
	const content = "a\x00b\tc\n"
	sum := sha256.Sum256([]byte(content))
	want := hex.EncodeToString(sum[:])
	answer, length := content, ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, _ := io.ReadAll(r.Body)
		switch r.URL.Query().Get("log_comment") {
		case "unknown:blobs":
			if got := r.URL.Query().Get("param_prefix"); got != `/s/tab\there/` {
				t.Errorf("prefix %q", got)
			}
			if !strings.Contains(string(q), "argMax(size, ver), argMax(sha256, ver)") {
				t.Errorf("not the newest version: %s", q)
			}
			io.WriteString(w, "/s/tab\\there/x.txt\t6\t"+want+"\n")
		case "unknown:blob":
			if r.URL.Query().Get("param_sum") != want || !strings.HasSuffix(string(q), "FORMAT RawBLOB") {
				t.Errorf("query %s of %s", q, r.URL.Query().Get("param_sum"))
			}
			if length != "" {
				w.Header().Set("Content-Length", length)
			}
			io.WriteString(w, answer)
		default:
			t.Errorf("query %q", r.URL.Query().Get("log_comment"))
		}
	}))
	defer ts.Close()
	c, err := New(ts.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	c = c.WithTool("unknown")
	list, err := c.Blobs(t.Context(), "/s/tab\there/")
	if err != nil || len(list) != 1 || list[0] != (Blob{Path: "/s/tab\there/x.txt", Size: 6, SHA256: want}) {
		t.Fatalf("%+v %v", list, err)
	}
	read := func() (string, error) {
		r, err := c.OpenBlob(t.Context(), list[0])
		if err != nil {
			return "", err
		}
		defer r.Close()
		data, err := io.ReadAll(r)
		return string(data), err
	}
	if got, err := read(); err != nil || got != content {
		t.Fatalf("%q %v", got, err)
	}
	for _, other := range []string{"", content[:3], content + "x", content} {
		if answer = other; other == content {
			length = "99" // all bytes came, the connection broke before the end
		}
		var se *SourceError
		if got, err := read(); !errors.As(err, &se) {
			t.Fatalf("answer %q read as %q with error %v", other, got, err)
		}
	}
}
