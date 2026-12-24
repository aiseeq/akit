package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"sort"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

// transcriptFile — байты транскрипта, одни и те же из двух мест: файл на диске или строки raw с хвостом файла за
// ними. Читатели берут его и место не различают. ReadAt не для одновременных вызовов.
type transcriptFile struct {
	io.ReaderAt
	size       int64
	stream     func() (io.ReadCloser, error)      // байты с начала до size
	sequential func(int64) (io.ReadCloser, error) // байты с этого места до size одним потоком; nil — читать через ReadAt
}

var openTranscript = os.Open

// transcriptFileError is a failure to read one transcript from the disk: the database may still answer for the others.
type transcriptFileError struct{ err error }

func (e transcriptFileError) Error() string { return e.err.Error() }
func (e transcriptFileError) Unwrap() error { return e.err }

func asTranscriptFileError(err error) error {
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if isTranscriptFileError(err) {
		return err
	}
	return transcriptFileError{err: err}
}

func isTranscriptFileError(err error) bool {
	var fileErr transcriptFileError
	return errors.As(err, &fileErr)
}

// withTranscript — fn на байтах транскрипта: из базы, а если база не отдаёт его целиком (его нет, файл усечён или
// переписан, в raw пропуск) или чтение из неё оборвалось — из файла; fn тогда вызывается снова, как и после сбоя потока
// sequential.
func withTranscript[T any](path string, fn func(transcriptFile) (T, error)) (T, error) {
	var none T
	if db := workingWordDB(); db != nil {
		var out T
		err := db.read(func() error {
			stored, err := db.openStored(path)
			if err != nil {
				return err
			}
			defer stored.disk.Close() // у невыросшего файла nil: ошибка ErrInvalid и только
			file := transcriptFile{ReaderAt: stored, size: stored.size, stream: stored.stream}
			if stored.loaded() > rawBlock { // меньшее ReadAt держит в block целиком
				file.sequential = stored.sequential
			}
			out, err = fn(file)
			var streamErr briefStreamError
			if errors.As(err, &streamErr) {
				file.sequential = nil
				out, err = fn(file)
			}
			if err == nil && stored.disk != nil {
				err = tailStays(stored.file)
			}
			return err
		})
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, errReadFile) {
			return none, err
		}
	}
	disk, err := openTranscript(path)
	if err != nil {
		return none, fmt.Errorf("transcript: %w", asTranscriptFileError(err))
	}
	defer disk.Close()
	st, err := disk.Stat()
	if err != nil {
		return none, fmt.Errorf("transcript: %w", asTranscriptFileError(err))
	}
	out, err := fn(transcriptFile{ReaderAt: disk, size: st.Size(), stream: func() (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(disk, 0, st.Size())), nil
	}})
	return out, asTranscriptFileError(err)
}

// storedTranscript — строки транскрипта из raw (первые file.Ingested байт файла), за ними хвост с диска.
type storedTranscript struct {
	client *transcriptdb.Client
	file   transcriptdb.File
	size   int64
	disk   *os.File // nil — файл не вырос
	starts []int64  // место каждой строки raw в файле, за ними конец последней; читает places
	block  []byte   // последние прочитанные строки raw
	at     int64    // их место
}

// openStored — транскрипт из базы; errReadFile — база не отдаёт его целиком.
func (d *wordDB) openStored(path string) (*storedTranscript, error) {
	file, err := d.file(path)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &storedTranscript{client: d.client, file: file, size: int64(file.Ingested)}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("transcript: %w", asTranscriptFileError(err))
	}
	s := &storedTranscript{client: d.client, file: file, size: st.Size()}
	if s.size != s.loaded() {
		s.disk, err = openTail(s.file)
	}
	return s, err
}

func (s *storedTranscript) loaded() int64 { return int64(s.file.Ingested) }

func (s *storedTranscript) stream() (io.ReadCloser, error) {
	raw, err := s.client.OpenLoaded(context.Background(), s.file)
	if err != nil {
		return nil, err
	}
	return s.withTail(raw, raw, 0), nil
}

// sequential — байты с места from до size: строки raw одним запросом, за ними хвост с диска. from — начало строки;
// строка raw не на месте из starts — errReadFile: raw перезаписан между чтениями.
func (s *storedTranscript) sequential(from int64) (io.ReadCloser, error) {
	if err := s.places(); err != nil {
		return nil, err
	}
	first := sort.Search(len(s.starts)-1, func(i int) bool { return s.starts[i] >= from })
	if from < s.loaded() && s.starts[first] != from {
		return nil, errReadFile
	}
	raw, err := s.client.OpenLines(context.Background(), s.file, uint32(first)+1, s.file.Lines)
	if err != nil {
		return nil, err
	}
	placed := &placedLines{Reader: raw, starts: s.starts, at: s.starts[first], line: first}
	return s.withTail(placed, raw, from), nil
}

// withTail — loaded, за ним хвост файла с диска не раньше места from; Close закрывает raw.
func (s *storedTranscript) withTail(loaded io.Reader, raw io.Closer, from int64) io.ReadCloser {
	if s.size > s.loaded() {
		from = max(from, s.loaded())
		loaded = io.MultiReader(loaded, io.NewSectionReader(s.disk, from, s.size-from))
	}
	return struct {
		io.Reader
		io.Closer
	}{loaded, raw}
}

// placedLines сверяет место каждой строки с starts; последнее в starts — конец строк raw.
type placedLines struct {
	io.Reader
	starts []int64
	at     int64
	line   int
}

func (p *placedLines) Read(b []byte) (int, error) {
	n, err := p.Reader.Read(b)
	rest := b[:n]
	for i := bytes.IndexByte(rest, '\n'); i >= 0; i = bytes.IndexByte(rest, '\n') {
		p.line, p.at, rest = p.line+1, p.at+int64(i)+1, rest[i+1:]
		if p.line >= len(p.starts) || p.starts[p.line] != p.at {
			return 0, errReadFile
		}
	}
	p.at += int64(len(rest))
	if errors.Is(err, io.EOF) && (p.line != len(p.starts)-1 || p.at != p.starts[p.line]) {
		return 0, errReadFile
	}
	return n, err
}

func (s *storedTranscript) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for n < len(p) && off < s.size {
		if off >= s.loaded() {
			k, err := s.disk.ReadAt(p[n:min(int64(len(p)), int64(n)+s.size-off)], off)
			n, off = n+k, off+int64(k)
			if err != nil {
				return n, err
			}
			continue
		}
		if off < s.at || off >= s.at+int64(len(s.block)) {
			if err := s.load(off); err != nil {
				return n, err
			}
		}
		k := copy(p[n:], s.block[off-s.at:])
		n, off = n+k, off+int64(k)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// rawBlock — сколько байт raw берёт одно чтение: гранула таблицы, меньше база с диска не читает.
const rawBlock = 1 << 20

// places читает starts, если их ещё нет; строк в raw нет — errReadFile.
func (s *storedTranscript) places() error {
	if s.starts != nil {
		return nil
	}
	starts, err := s.client.LineOffsets(context.Background(), s.file)
	if err != nil {
		return err
	}
	if len(starts) == 0 {
		return fmt.Errorf("%s: the database has no lines of it: %w", s.file.Path, errReadFile)
	}
	s.starts = append(starts, s.loaded())
	return nil
}

// load читает в block строки, которые покрывают блок с местом off.
func (s *storedTranscript) load(off int64) error {
	if err := s.places(); err != nil {
		return err
	}
	from := off - off%rawBlock
	first := sort.Search(len(s.starts), func(i int) bool { return s.starts[i] > from })
	last := sort.Search(len(s.starts)-1, func(i int) bool { return s.starts[i] >= from+rawBlock })
	raw, err := s.client.OpenLines(context.Background(), s.file, uint32(first), uint32(last))
	if err != nil {
		return err
	}
	defer raw.Close()
	s.block, s.at = nil, s.starts[first-1]
	size := s.starts[last] - s.at
	block := bytes.NewBuffer(make([]byte, 0, size+bytes.MinRead))
	if _, err := block.ReadFrom(raw); err != nil {
		return fmt.Errorf("transcript lines: %w", err)
	}
	if int64(block.Len()) != size {
		return errReadFile // строки перезаписаны между чтением мест и чтением строк
	}
	s.block = block.Bytes()
	return nil
}

// openTail открывает файл, выросший за строки базы. Усечён или переписан (последние загруженные байты уже не те) —
// errReadFile.
func openTail(f transcriptdb.File) (*os.File, error) {
	disk, err := openTranscript(f.Path)
	if err != nil {
		return nil, fmt.Errorf("transcript: %w", asTranscriptFileError(err))
	}
	end := int64(f.Ingested)
	from := max(end-transcriptdb.TailBytes, 0)
	loaded := make([]byte, end-from)
	if _, err := disk.ReadAt(loaded, from); err != nil {
		disk.Close()
		if errors.Is(err, io.EOF) {
			return nil, errReadFile
		}
		return nil, fmt.Errorf("transcript tail: %w", asTranscriptFileError(err))
	}
	if transcriptdb.TailSum(loaded) != f.Tail {
		disk.Close()
		return nil, errReadFile
	}
	return disk, nil
}

// tailStays — за время чтения хвоста файл под ним не переписан; удалённый прочитан до удаления.
func tailStays(f transcriptdb.File) error {
	disk, err := openTail(f)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return disk.Close()
}

// tailLines — реплики и ответы агента из хвоста файла за строками базы. errReadFile — по одному хвосту их не узнать:
// ответ окна вопроса (вызов мог быть раньше), битая строка (её номер считается с начала файла), rollout codex.
func tailLines(f transcriptdb.File, keep func([]byte) bool) ([]line, error) {
	if transcriptdb.IsCodexKind(f.Kind) {
		return nil, errReadFile
	}
	disk, err := openTail(f)
	if err != nil {
		return nil, err
	}
	defer disk.Close()
	answers := false
	tail := io.NewSectionReader(disk, int64(f.Ingested), math.MaxInt64-int64(f.Ingested))
	lines, meta, err := readEvents(f.Path, tail, func(raw []byte) bool {
		kept := keep == nil || keep(raw)
		answers = answers || kept && bytes.Contains(raw, []byte(`"answers"`))
		return kept
	})
	if err != nil {
		return nil, fmt.Errorf("%w: tail: %w", errReadFile, asTranscriptFileError(err))
	}
	if meta.Bad > 0 || answers {
		return nil, errReadFile
	}
	if err := tailStays(f); err != nil {
		return nil, err
	}
	for i := range lines {
		lines[i].no += int(f.Lines)
	}
	return lines, nil
}
