package transcript

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// refMinID is the shortest session id a reference may give.
const refMinID = 6

// RefFiles returns the files of the database a reference may mean, one row for a path, the one loaded last; give them
// to FindEventsInFiles. A reference is id:line, a session id or its start, the name of a live session or a transcript
// path. home is the folder of the user whose transcripts they are. If part of the registry of live sessions cannot be
// read, the files come with an error.
func RefFiles(ctx context.Context, client *transcriptdb.Client, home, ref string) ([]transcriptdb.File, error) {
	alive, aliveErr := session.ForHome(home).Alive()
	if aliveErr != nil {
		aliveErr = fmt.Errorf("read live session names: %w", aliveErr)
	}
	where, params := RefFilesWhere(home, []string{ref}, alive)
	if where == "" {
		return nil, aliveErr
	}
	rows, err := client.Files(ctx, where, params)
	if err != nil {
		return nil, errors.Join(err, aliveErr)
	}
	byPath := make(map[string]int, len(rows))
	var files []transcriptdb.File
	for i := range rows {
		at, ok := byPath[rows[i].Path]
		switch {
		case !ok:
			byPath[rows[i].Path] = len(files)
			files = append(files, rows[i])
		case rows[i].LoadedMS >= files[at].LoadedMS:
			// A path written again after its file was deleted gets a new id: the later row is the file there now.
			files[at] = rows[i]
		}
	}
	return files, aliveErr
}

// RefFilesWhere is the condition on the files table that finds the files of the references (see RefFiles), and its
// parameters. It is empty if no reference can name a file. alive are the live sessions by name.
func RefFilesWhere(home string, refs []string, alive map[string]session.Info) (where string, params map[string]string) {
	return refFilesWhere(home, refs, alive, false)
}

// RefEventFilesWhere also finds external Codex rollouts by the UUID in their filename, for event references.
func RefEventFilesWhere(home string, refs []string, alive map[string]session.Info) (where string, params map[string]string) {
	return refFilesWhere(home, refs, alive, true)
}

func refFilesWhere(home string, refs []string, alive map[string]session.Info, eventRef bool) (where string, params map[string]string) {
	params = map[string]string{}
	var ids, paths []string
	for _, ref := range refs {
		if id, _, ok, err := ParseEventRef(ref); ok && err == nil {
			ref = id
		}
		ref = RefName(ref, home)
		if isRefPath(ref) {
			paths = append(paths, ref)
			continue
		}
		if in, ok := alive[ref]; ok {
			ids = append(ids, in.SessionID)
		} else if len(ref) >= refMinID {
			ids = append(ids, ref)
		}
	}
	var conds []string
	if len(paths) > 0 {
		params["find_paths"] = transcriptdb.Strings(paths)
		conds = append(conds, "path IN {find_paths:Array(String)}")
	}
	for i, id := range ids {
		key := fmt.Sprintf("find_id_%d", i)
		params[key] = id
		// A session id finds external rollouts only for an event reference or an explicit path.
		conds = append(conds, "(kind != '"+transcriptdb.KindCodexExt+"' AND (startsWith(session, {"+key+":String}) OR position(path, {"+key+":String}) > 0))")
		if eventRef {
			conds = append(conds, "(kind = '"+transcriptdb.KindCodexExt+"' AND startsWith(extract(arrayElement(splitByChar('/', path), -1), '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})'), {"+key+":String}))")
		}
	}
	return strings.Join(conds, " OR "), params
}

// RefName normalizes a reference without a line: it strips "id:", expands "~/", and turns a filesystem path into the
// name the transcript has under home.
func RefName(ref, home string) string {
	ref = strings.TrimPrefix(ref, "id:")
	if strings.HasPrefix(ref, "~/") {
		ref = filepath.Join(home, ref[2:])
	}
	if isRefPath(ref) {
		return refPath(ref, home)
	}
	return ref
}

func isRefPath(ref string) bool {
	return strings.HasSuffix(ref, ".jsonl") || strings.Contains(ref, string(filepath.Separator))
}

// refPath is the name a transcript path has in the search area: the path as it is spelled under home, the way
// the loader stores it, whatever symlinks the given path, home or the transcript roots go through. A project link
// keeps its own name: the loader lists the files under the link as well. A path that does not resolve is returned
// absolute and uncleaned: a lexical ".." after a symlink may name another, existing file.
func refPath(path, home string) string {
	if !filepath.IsAbs(path) {
		if cwd, err := os.Getwd(); err == nil {
			path = cwd + string(filepath.Separator) + path
		}
	}
	roots := refRoots(home)
	if !hasDotDot(path) { // without ".." the lexical form names the same file as the kernel walk
		if clean := filepath.Clean(path); roots.lexical(clean) {
			return clean
		}
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return roots.homeForm(resolved)
	}
	return path
}

func hasDotDot(path string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..")
}

// refRoot is a transcript root as spelled for the loader and as the kernel resolves it.
type refRoot struct{ spelled, real string }

// refRootList are the transcript roots, each spelled as the loader lists it and as the kernel resolves it.
type refRootList []refRoot

// refRoots are the folders the loader lists transcripts in under home: Claude projects, worker tasks and the
// default Codex sessions, each cut at its first glob segment, which no symlink resolves. The roots of the Codex roots
// file are not read here: a broken file must not fail a path argument; a path under such a root keeps the name
// the kernel resolves it to.
func refRoots(home string) refRootList {
	dirs := append([]string{session.ProjectsDir(home), WorkerSessions(home)}, DefaultCodexRoots(home)...)
	roots := make(refRootList, 0, len(dirs))
	for _, dir := range dirs {
		spelled := absoluteRefRoot(CodexRootBase(dir))
		roots = append(roots, refRoot{spelled: spelled, real: realRefRoot(spelled)})
	}
	return roots
}

func absoluteRefRoot(path string) string {
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}
	return path
}

func realRefRoot(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// lexical tells whether a path is spelled under a transcript root.
func (r refRootList) lexical(path string) bool {
	return slices.ContainsFunc(r, func(root refRoot) bool { return underRefDir(path, root.spelled) })
}

// homeForm spells a resolved path under the transcript root it lies in.
func (r refRootList) homeForm(path string) string {
	for _, root := range r {
		if rest, ok := strings.CutPrefix(path, root.real+string(filepath.Separator)); ok {
			return filepath.Join(root.spelled, rest)
		}
	}
	return path
}

func underRefDir(path, dir string) bool {
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}
