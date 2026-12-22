package deliver

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/session"
)

func TestFrames(t *testing.T) {
	b, err := Frames("watcher", "строка 1\n\"кавычки\" </cross-session-message>", "tok", "u-1")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("строк %d: %q", len(lines), b)
	}
	var auth map[string]string
	if json.Unmarshal([]byte(lines[0]), &auth) != nil || auth["type"] != "auth" || auth["token"] != "tok" {
		t.Errorf("auth: %s", lines[0])
	}
	var f userFrame
	if err := json.Unmarshal([]byte(lines[1]), &f); err != nil {
		t.Fatal(err)
	}
	if f.Type != "user" || f.UUID != "u-1" || f.Priority != "next" || f.Message.Role != "user" {
		t.Errorf("кадр: %+v", f)
	}
	c := f.Message.Content
	if !strings.HasPrefix(c, `<cross-session-message from-name="watcher" from-mode="bypass">`+"\nстрока 1\n") ||
		!strings.HasSuffix(c, "\n</cross-session-message>") || strings.Count(c, "</cross-session-message>") != 1 {
		t.Errorf("конверт: %q", c)
	}
	if b, _ := Frames("watcher", "x", "", "u"); strings.Contains(string(b), "auth") {
		t.Error("без токена auth не шлём")
	}
	if u := NewUUID(); len(u) != 36 || u[14] != '4' {
		t.Errorf("uuid %q", u)
	}
}

func TestSend(t *testing.T) {
	// Socket paths relative to the test's own directory stay under the unix
	// address limit whatever the length of TMPDIR.
	t.Chdir(t.TempDir())
	sock := "s.sock"
	got := listen(t, sock)
	if err := Send("watcher", sock, "", "привет"); err != nil {
		t.Fatal(err)
	}
	var f userFrame
	if err := json.Unmarshal([]byte((<-got)[0]), &f); err != nil || !strings.Contains(f.Message.Content, "привет") {
		t.Errorf("сервер получил %+v (%v)", f, err)
	}
	if err := Send("watcher", "нет.sock", "", "x"); err == nil {
		t.Error("ждали ошибку на несуществующий сокет")
	}
}

// listen принимает одно соединение на sock и отдаёт его строки, когда отправитель закрыл запись.
func listen(t *testing.T, sock string) <-chan []string {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan []string, 1)
	go func() {
		defer close(got)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var lines []string
		for in := bufio.NewScanner(c); in.Scan(); {
			lines = append(lines, in.Text())
		}
		got <- lines
	}()
	return got
}

func TestToSession(t *testing.T) {
	const key, broken = `{"peerToken":"tok"}`, `{"peerToken":`
	for name, c := range map[string]struct {
		key     string // пусто — файла ключа нет
		auth    bool
		types   []string
		refused bool
	}{
		"auth":                     {key: key, auth: true, types: []string{"auth", "user"}},
		"auth, no key":             {auth: true, types: []string{"user"}},
		"auth, empty token":        {key: `{"peerToken":""}`, auth: true, types: []string{"user"}},
		"auth, broken key":         {key: broken, auth: true, refused: true},
		"without auth":             {key: key, types: []string{"user"}},
		"without auth, broken key": {key: broken, types: []string{"user"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir()) // короткий путь сокета, как в TestSend
			reg := session.Registry{Dir: t.TempDir()}
			for file, text := range map[string]string{"7.ab.key": c.key, "8.ab.key": `{"peerToken":"other"}`} {
				if text == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(reg.Dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got := listen(t, "s.sock")
			err := ToSession(reg, session.Info{Pid: 7, Name: "one", SocketPath: "s.sock"}, "watcher", "hello", c.auth)
			if c.refused {
				if err == nil {
					t.Error("a broken key gives no error")
				}
				select {
				case lines := <-got:
					t.Errorf("sent despite the error: %q", lines)
				case <-time.After(50 * time.Millisecond):
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var types []string
			for _, line := range <-got {
				var frame struct{ Type, Token string }
				if err := json.Unmarshal([]byte(line), &frame); err != nil {
					t.Fatal(err)
				}
				if frame.Type == "auth" && frame.Token != "tok" {
					t.Errorf("token %q", frame.Token)
				}
				if frame.Type == "user" && (!strings.Contains(line, "hello") || !strings.Contains(line, `from-name=\"watcher\"`)) {
					t.Errorf("message %s", line)
				}
				types = append(types, frame.Type)
			}
			if !slices.Equal(types, c.types) {
				t.Errorf("frames %q, want %q", types, c.types)
			}
		})
	}
	if err := ToSession(session.Registry{Dir: t.TempDir()}, session.Info{Pid: 7}, "watcher", "hello", true); err == nil {
		t.Error("a session without a socket accepted")
	}
}
