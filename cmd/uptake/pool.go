package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// samplePool holds the candidates for the samples of a report, of which a few dozen are printed: their commands and
// outputs, whole texts of a week, lie in a file and only their places in memory. The file has no name, so it goes
// with the process.
type samplePool struct {
	dir  string // of the file; "" is the system folder for temporary files
	file *os.File
	size int64
	err  error // the first failure; the report is not written then
}

// sampleRef is the place of a candidate in the file.
type sampleRef struct{ at, size int64 }

type storedSample struct{ Kind, Ref, Agent, Command, Output, Reason, Day string }

func (p *samplePool) add(e *example) sampleRef {
	if p.err != nil {
		return sampleRef{}
	}
	if p.file == nil {
		if p.err = p.open(); p.err != nil {
			return sampleRef{}
		}
	}
	data, err := json.Marshal(storedSample{e.kind, e.ref, e.agent, e.command, e.output, e.reason, e.day})
	if err == nil {
		_, err = p.file.WriteAt(data, p.size)
	}
	if err != nil {
		p.err = fmt.Errorf("store a sample: %w", err)
		return sampleRef{}
	}
	ref := sampleRef{p.size, int64(len(data))}
	p.size += ref.size
	return ref
}

func (p *samplePool) open() error {
	f, err := os.CreateTemp(p.dir, "akit-uptake-samples-")
	if err != nil {
		return fmt.Errorf("create the file of samples: %w", err)
	}
	if err := os.Remove(f.Name()); err != nil {
		return errors.Join(fmt.Errorf("unlink the file of samples: %w", err), f.Close())
	}
	p.file = f
	return nil
}

func (p *samplePool) get(ref sampleRef) (example, error) {
	if p.err != nil {
		return example{}, p.err
	}
	data := make([]byte, ref.size)
	if _, err := io.ReadFull(io.NewSectionReader(p.file, ref.at, ref.size), data); err != nil {
		return example{}, fmt.Errorf("read a sample: %w", err)
	}
	var s storedSample
	if err := json.Unmarshal(data, &s); err != nil {
		return example{}, fmt.Errorf("read a sample: %w", err)
	}
	return example{kind: s.Kind, ref: s.Ref, agent: s.Agent, command: s.Command, output: s.Output, reason: s.Reason, day: s.Day}, nil
}
