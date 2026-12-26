package taskstate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadTransferLedger(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		rows    int
		bad     []int
		missing bool
	}{
		{name: "whole", data: `{"slug":"one","key":"X-1"}` + "\n", rows: 1},
		{name: "broken middle and truncated end", data: `{"slug":"one"}` + "\n{broken\n" + `{"slug":`, rows: 1, bad: []int{2, 3}},
		{name: "empty", data: ""},
		{name: "no final newline", data: `{"slug":"one"}`, rows: 1},
		{name: "missing", missing: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".transferred.jsonl")
			if !tt.missing {
				if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rows, bad, err := ReadTransferLedger(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != tt.rows || len(bad) != len(tt.bad) {
				t.Fatalf("ParseTransferLedger = %d records, %v; want %d, %v", len(rows), bad, tt.rows, tt.bad)
			}
			for i, line := range bad {
				if line.Number != tt.bad[i] || line.Err == nil {
					t.Fatalf("bad line %d has number %d, want %d", i, line.Number, tt.bad[i])
				}
				if tt.name == "broken middle and truncated end" && line.Number == 2 && line.Err.Error() == "" {
					t.Fatalf("middle bad line has no JSON error: %#v", line)
				}
			}
		})
	}
}
