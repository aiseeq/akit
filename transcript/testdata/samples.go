// Package testdata holds the sample transcripts for the tests of other packages. An embedded file enters the key of the go
// test cache by its content; one that a test opens enters it by the path of the tree and the time of the file too.
package testdata

import "embed"

// Samples are claude.jsonl and codex.jsonl.
//
//go:embed *.jsonl
var Samples embed.FS
