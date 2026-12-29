package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSelectTSVTurnsInBandExceptionIntoError(t *testing.T) {
	var requestURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestURL = r.URL.RawQuery
		w.Header().Set("X-ClickHouse-Exception-Tag", "TEST")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "first row\n__exception__\r\nCode: 241. injected\n")
	}))
	defer ts.Close()
	srv, err := newServer(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := srv.selectTSV(context.Background(), "SELECT value", time.Minute, nil)
	if err == nil || rows != nil {
		t.Fatalf("rows=%q err=%v, want an error and no rows", rows, err)
	}
	params, err := url.ParseQuery(requestURL)
	if err != nil {
		t.Fatal(err)
	}
	if got := params.Get("database"); got != "system" {
		t.Errorf("database=%q", got)
	}
	if got := params.Get("readonly"); got != "1" {
		t.Errorf("readonly=%q", got)
	}
	if got := params.Get("log_comment"); !strings.HasPrefix(got, "tlfeed:") {
		t.Errorf("log_comment=%q", got)
	}
}

func TestRetryReadAfterInBandException(t *testing.T) {
	requests := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			writeException(w)
			return
		}
		_, _ = io.WriteString(w, "value\n")
	}))
	defer ts.Close()
	srv, err := newServer(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(config{}, srv, make(chan struct{}), io.Discard, newStatus(""))
	l.backoff = time.Millisecond
	var value string
	err = l.retry("read value", func() error {
		rows, err := srv.selectTSV(context.Background(), "SELECT value", time.Minute, nil)
		if err == nil && len(rows) != 0 && len(rows[0]) != 0 {
			value = rows[0][0]
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if requests != 2 || value != "value" {
		t.Fatalf("requests=%d value=%q, want two requests and value", requests, value)
	}
}

func TestStartReadsServerIDBeforeCreatingDatabase(t *testing.T) {
	fake, _ := newFake(t)
	created := false
	var firstSelectDB string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		query := r.URL.Query().Get("query")
		if query == "" {
			query = string(body)
		}
		if strings.HasPrefix(query, "SELECT ") && firstSelectDB == "" {
			firstSelectDB = r.URL.Query().Get("database")
		}
		if strings.HasPrefix(query, "SELECT ") && !created && r.URL.Query().Get("database") != "system" {
			http.Error(w, "Code: 81. Database tq doesn't exist", http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(query, "CREATE DATABASE IF NOT EXISTS tq") {
			created = true
		}
		fake.ServeHTTP(w, r)
	}))
	defer ts.Close()
	srv, err := newServer(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	l := newLoader(config{home: home, db: "tq", lock: t.TempDir()}, srv, make(chan struct{}), io.Discard, newStatus(""))
	l.dirs.w = noWatch{}
	if _, err := l.start(); err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("database was not created")
	}
	if firstSelectDB != "system" {
		t.Fatalf("first SELECT used database %q, want system", firstSelectDB)
	}
	if l.lockFile != nil {
		_ = l.lockFile.Close()
	}
}

func TestRawTSVStreamKeepsEmptyAndCarriageReturnLines(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "1\talpha\n2\t\n3\tlast\\r\n")
	}))
	defer ts.Close()
	srv, err := newServer(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	err = srv.eachTSV(context.Background(), "SELECT line, raw FROM example.raw ORDER BY line", time.Minute, nil, func(row []string) error {
		if len(row) != 2 {
			return fmt.Errorf("got %d fields", len(row))
		}
		_, err := io.WriteString(&got, row[1]+"\n")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "alpha\n\nlast\r\n"; got.String() != want {
		t.Fatalf("raw bytes %q, want %q", got.String(), want)
	}
}

func TestSelectValueRefusesAnythingButOneValue(t *testing.T) {
	for answer, want := range map[string]string{"7\n": "7", "": "", "1\n2\n": "", "1\t2\n": ""} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) }))
		srv, err := newServer(ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		got, err := srv.selectValue(context.Background(), "SELECT value", time.Minute)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("answer %q: value %q, error %v", answer, got, err)
		}
		ts.Close()
	}
}
