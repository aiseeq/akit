package transcriptdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// State is the loader heartbeat and the latest committed event boundary.
type State struct {
	Heartbeat string    `json:"heartbeat"`
	DBThrough time.Time `json:"db_through"`
	Home      string    `json:"home"`
	Error     string    `json:"error"`
	// Unread are the transcripts the loader could not read at its last look: the database may lack their newest lines
	// even before DBThrough. Nil: not known, the loader has just started or is older than this field.
	Unread []UnreadFile `json:"unread"`
	path   string       // of the state file
}

// UnreadFile is a transcript that is there and does not read.
type UnreadFile struct {
	Path  string    `json:"path"`
	Since time.Time `json:"since"` // the first failure in a row
	Error string    `json:"error"`
}

// CheckHealth validates the same tlfeed state file used by every transcript database client.
func CheckHealth(home string) (State, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(home, ".local", "state")
	}
	st := State{path: filepath.Join(base, "akit", "tlfeed", "state.json")}
	if err := readState(st.path, &st); err != nil {
		return State{}, err
	}
	if err := checkRunning(st.Heartbeat, st.Error, time.Now()); err != nil {
		return State{}, err
	}
	if filepath.Clean(st.Home) != filepath.Clean(home) {
		return State{}, errors.New("tlfeed home does not match this home")
	}
	if st.DBThrough.IsZero() {
		return State{}, errors.New("tlfeed has no successful db_through boundary")
	}
	if time.Since(st.DBThrough) > 10*time.Minute {
		return State{}, errors.New("tlfeed db_through is stale")
	}
	return st, nil
}

// CheckComplete tells, for one who is about to move or delete transcripts, that tlfeed has nothing left to store: by the
// state file at path the loader runs without errors, no complete line of the files it knows waits for the server and no
// file stored whole waits to be stored, and that every file it looked at reads. A file it has not met yet and a last line without its end are not in the state:
// whether the database has a given transcript is asked of the database. It is stricter than CheckHealth: a field missing
// from the state is a refusal. Whose transcripts the loader follows and how old db_through is, it does not check.
func CheckComplete(path string, now time.Time) error {
	var st struct {
		Heartbeat string        `json:"heartbeat"`
		Error     *string       `json:"error"`
		LagBytes  *int64        `json:"lag_bytes"`
		BlobsLeft *int64        `json:"blobs_left"` // null until the files are listed
		BlobError *string       `json:"blob_error"`
		Unread    *[]UnreadFile `json:"unread"` // null until the first pass
	}
	if err := readState(path, &st); err != nil {
		return err
	}
	switch {
	case st.Error == nil:
		return errors.New("tlfeed state has no error field")
	case st.LagBytes == nil:
		return errors.New("tlfeed state has no lag_bytes")
	case st.BlobError == nil:
		return errors.New("tlfeed state has no blob_error")
	case st.BlobsLeft == nil:
		return errors.New("tlfeed has not counted blobs_left yet")
	case st.Unread == nil:
		return errors.New("tlfeed has not told the unread files yet")
	}
	err := checkRunning(st.Heartbeat, *st.Error, now)
	if errors.Is(err, errHeartbeat) {
		return fmt.Errorf("%w: %q", err, st.Heartbeat)
	}
	if err != nil {
		return err
	}
	switch {
	case *st.BlobError != "":
		return fmt.Errorf("tlfeed reports a blob_error: %s", *st.BlobError)
	case *st.LagBytes != 0:
		return fmt.Errorf("tlfeed has lines to store: lag_bytes is %d", *st.LagBytes)
	case *st.BlobsLeft != 0:
		return fmt.Errorf("tlfeed has whole files to store: blobs_left is %d", *st.BlobsLeft)
	case len(*st.Unread) != 0:
		return fmt.Errorf("tlfeed cannot read %d transcripts, %s among them: %s", len(*st.Unread), (*st.Unread)[0].Path, (*st.Unread)[0].Error)
	}
	return nil
}

func readState(path string, st any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read tlfeed state: %w", err)
	}
	if err := json.Unmarshal(data, st); err != nil {
		return fmt.Errorf("read tlfeed state: %w", err)
	}
	return nil
}

var errHeartbeat = errors.New("tlfeed heartbeat is stale or invalid")

// checkRunning tells that the loader wrote its state in the last minutes and its last attempt succeeded.
func checkRunning(heartbeat, failure string, now time.Time) error {
	at, err := time.Parse(time.RFC3339Nano, heartbeat)
	if err != nil || now.Sub(at) > 10*time.Minute || at.After(now.Add(time.Minute)) {
		return errHeartbeat
	}
	if failure != "" {
		return fmt.Errorf("tlfeed reports an error: %s", failure)
	}
	return nil
}

// unreadShown is how many unread transcripts Freshness names.
const unreadShown = 3

// Freshness is FreshnessLine and, when some transcripts do not read, a line that names them.
func (st State) Freshness(tool string, now time.Time) string {
	line := FreshnessLine(tool, st.DBThrough, now)
	if st.Unread == nil {
		return line + tool + ": полнота ответа не проверена: tlfeed ещё не прочитал все транскрипты после запуска\n"
	}
	if len(st.Unread) == 0 {
		return line
	}
	named := make([]string, 0, unreadShown+1)
	for _, f := range st.Unread[:min(len(st.Unread), unreadShown)] {
		named = append(named, fmt.Sprintf("%s (с %s: %s)", f.Path, f.Since.Local().Format("2006-01-02 15:04"), f.Error))
	}
	if left := len(st.Unread) - unreadShown; left > 0 {
		named = append(named, fmt.Sprintf("ещё %d, все — в unread файла %s", left, st.path))
	}
	return line + fmt.Sprintf("%s: ответ может быть неполным, не читаются транскрипты: %s\n", tool, strings.Join(named, "; "))
}

// FreshnessLine formats the status line emitted after a successful database answer.
func FreshnessLine(tool string, through, now time.Time) string {
	format := "15:04:05"
	if y, m, d := through.Local().Date(); y != now.Local().Year() || m != now.Local().Month() || d != now.Local().Day() {
		format = "2006-01-02 15:04:05"
	}
	return fmt.Sprintf("%s: данные актуальны на %s\n", tool, through.Local().Format(format))
}
