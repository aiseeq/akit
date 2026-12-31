package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// scanRecords — сколько первых записей транскрипта смотреть в поисках cwd: первые
// записи (название, режим) cwd не несут, он появляется у первой реплики.
const scanRecords = 200

// Transcript — где лежит транскрипт сессии и в какой папке она шла.
type Transcript struct {
	ID   string
	Path string // <projects>/<папка проекта>/<id>.jsonl
	Cwd  string // рабочая папка сессии из первой записи с cwd; "" — записи с cwd ещё нет
}

// ProjectsDir — папка транскриптов в домашней папке пользователя.
func ProjectsDir(home string) string { return filepath.Join(home, ".claude", "projects") }

// Describe находит транскрипт сессии id в папке транскриптов projects и читает
// его cwd. Транскрипта нет — ошибка с fs.ErrNotExist. Один id в двух папках
// проектов (сессию продолжили из другой папки) — берётся последний изменённый файл.
func Describe(projects, id string) (Transcript, error) {
	path, err := TranscriptPath(projects, id)
	if err != nil {
		return Transcript{}, err
	}
	cwd, err := transcriptCwd(path)
	if err != nil {
		return Transcript{}, err
	}
	return Transcript{ID: id, Path: path, Cwd: cwd}, nil
}

// TranscriptPath finds the most recently modified transcript for id without opening it.
func TranscriptPath(projects, id string) (string, error) {
	files, err := transcripts(projects, id)
	if err != nil {
		return "", err
	}
	var path string
	var newest int64
	for _, file := range files {
		if mt := file.info.ModTime().UnixNano(); path == "" || mt > newest {
			path, newest = file.path, mt
		}
	}
	if path == "" {
		return "", fmt.Errorf("транскрипт %s в %s: %w", id, projects, fs.ErrNotExist)
	}
	return path, nil
}

// ErrSeveralTranscripts means more than one transcript has the requested ID.
var ErrSeveralTranscripts = errors.New("several transcripts")

// OnlyTranscript returns the sole transcript with id and its file information. A file that a link to its folder shows once
// more is still one.
func OnlyTranscript(projects, id string) (string, fs.FileInfo, error) {
	files, err := transcripts(projects, id)
	if err != nil {
		return "", nil, err
	}
	if len(files) == 0 {
		return "", nil, fmt.Errorf("транскрипт %s в %s: %w", id, projects, fs.ErrNotExist)
	}
	first := files[0]
	for _, file := range files[1:] {
		if !os.SameFile(first.info, file.info) {
			return "", nil, fmt.Errorf("%w: %s, %s", ErrSeveralTranscripts, first.path, file.path)
		}
	}
	return first.path, first.info, nil
}

type transcriptFile struct {
	path string
	info fs.FileInfo
}

func transcripts(projects, id string) ([]transcriptFile, error) {
	if id == "" || filepath.Base(id) != id || id == "." || id == ".." {
		return nil, fmt.Errorf("id сессии %q: ожидается имя файла без папок", id)
	}
	entries, err := os.ReadDir(projects)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("транскрипт %s: %w", id, err)
	}
	var files []transcriptFile
	for _, entry := range entries {
		p := filepath.Join(projects, entry.Name(), id+".jsonl")
		fi, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			return nil, fmt.Errorf("транскрипт %s: %w", id, err)
		}
		files = append(files, transcriptFile{p, fi})
	}
	return files, nil
}

// transcriptCwd — cwd первой записи транскрипта, где он есть. Записи бывают
// большими (вложения инструкций), поэтому разбор потоковый.
func transcriptCwd(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("транскрипт: %w", err)
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	for range scanRecords {
		var rec struct {
			Cwd string `json:"cwd"`
		}
		err := dec.Decode(&rec)
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("транскрипт %s: %w", path, err)
		}
		if rec.Cwd != "" {
			return rec.Cwd, nil
		}
	}
	return "", nil
}
