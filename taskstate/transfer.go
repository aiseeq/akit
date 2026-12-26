package taskstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// TransferRecord is one entry in a .transferred.jsonl ledger.
type TransferRecord struct {
	At     string   `json:"at"`
	Slug   string   `json:"slug"`
	Stem   string   `json:"stem"`
	Back   string   `json:"back"`
	Key    string   `json:"key"`
	URL    string   `json:"url"`
	Blocks []string `json:"blocks,omitempty"`
	By     string   `json:"by"`
}

// TransferLedgerLine records a malformed line and its one-based line number.
type TransferLedgerLine struct {
	Number int
	Text   string
	Err    error
}

// ReadTransferLedger reads a .transferred.jsonl file and reports malformed lines separately. A missing file is empty.
func ReadTransferLedger(path string) ([]TransferRecord, []TransferLedgerLine, error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read transfer ledger %s: %w", path, err)
	}
	records, bad := parseTransferLedger(content)
	return records, bad, nil
}

func parseTransferLedger(content []byte) ([]TransferRecord, []TransferLedgerLine) {
	var records []TransferRecord
	var bad []TransferLedgerLine
	for n, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		if line == "" {
			continue
		}
		var record TransferRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			bad = append(bad, TransferLedgerLine{Number: n + 1, Text: line, Err: err})
			continue
		}
		records = append(records, record)
	}
	return records, bad
}
