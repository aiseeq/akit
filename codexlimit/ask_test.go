package codexlimit_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/codexlimit"
)

// server is an app server of shell: it reads the three requests, keeps the last one and goes on with the script then.
func server(t *testing.T, then string) (cmd *exec.Cmd, dir string) {
	t.Helper()
	dir = t.TempDir()
	cmd = exec.Command("sh", "-c", `read -r a; read -r b; read -r c; printf '%s' "$c" > request; `+then)
	cmd.Dir = dir
	return cmd, dir
}

func written(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

const refresh = `{"refreshToken":true}`

// The account of the login; a refresh writes the login file, so the server gets time to end by itself.
func ExampleAsk() {
	// In place of codex app-server a shell answers here.
	server := exec.Command("sh", "-c", `read -r a; read -r b; read -r c; echo '{"id":2,"result":{"account":{"planType":"pro"}}}'`)
	raw, err := codexlimit.Ask(context.Background(), server, "account/read", []byte(`{"refreshToken":true}`), codexlimit.Options{ExitWait: 2 * time.Second})
	fmt.Println(string(raw), err)
	// Output: {"account":{"planType":"pro"}} <nil>
}

func TestAsk(t *testing.T) {
	cmd, dir := server(t, `echo 'a log line'; echo ' {"id":2,"result":{"account":null}}'`)
	got, err := codexlimit.Ask(t.Context(), cmd, "account/read", []byte(refresh), codexlimit.Options{})
	if err != nil || string(got) != `{"account":null}` {
		t.Fatalf("%s, %v", got, err)
	}
	if got, want := written(t, dir, "request"), `{"id":2,"method":"account/read","params":{"refreshToken":true}}`; got != want {
		t.Errorf("request %s, want %s", got, want)
	}

	for then, want := range map[string]string{
		`echo '{"id":2}'`: "no result",
		`echo '{"id":2,"error":{"message":"not signed in"}}'`: "not signed in",
		`:`: "without an answer",
	} {
		cmd, _ := server(t, then)
		if _, err := codexlimit.Ask(t.Context(), cmd, "account/read", []byte(refresh), codexlimit.Options{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", then, err, want)
		}
	}

	cmd, dir = server(t, `echo '{"id":2,"result":1}'`)
	if _, err := codexlimit.Ask(t.Context(), cmd, "account/read", nil, codexlimit.Options{}); err != nil {
		t.Fatal(err)
	}
	if got, want := written(t, dir, "request"), `{"id":2,"method":"account/read"}`; got != want {
		t.Errorf("request without params %s, want %s", got, want)
	}
}

// With ExitWait the server ends by itself once its input is closed, and has the time to write what it holds.
func TestAskSendsOneLine(t *testing.T) {
	cmd, dir := server(t, `echo '{"id":2,"result":1}'`)
	if _, err := codexlimit.Ask(t.Context(), cmd, "account/read", []byte("{\n  \"refreshToken\": true\n}"), codexlimit.Options{}); err != nil {
		t.Fatal(err)
	}
	if got, want := written(t, dir, "request"), `{"id":2,"method":"account/read","params":{"refreshToken":true}}`; got != want {
		t.Errorf("request %s, want %s", got, want)
	}
}

func TestAskStartsNothingItCannotSendOrStop(t *testing.T) {
	for name, tc := range map[string]struct {
		params string
		wait   time.Duration
	}{
		"params are no JSON": {params: "{"},
		"negative wait":      {params: refresh, wait: -1},
		"wait over a day":    {params: refresh, wait: 25 * time.Hour},
	} {
		cmd, _ := server(t, `echo '{"id":2,"result":1}'`)
		_, err := codexlimit.Ask(t.Context(), cmd, "account/read", []byte(tc.params), codexlimit.Options{ExitWait: tc.wait})
		if err == nil || cmd.Process != nil {
			t.Errorf("%s: error %v, process %v", name, err, cmd.Process)
		}
	}
}

func TestAskLetsTheServerExit(t *testing.T) {
	t.Parallel()
	const saves = `echo '{"id":2,"result":{}}'; cat > /dev/null; sleep 0.2; head -c 300000 /dev/zero; echo saved > state`
	cmd, dir := server(t, saves)
	if _, err := codexlimit.Ask(t.Context(), cmd, "account/read", nil, codexlimit.Options{ExitWait: 20 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if written(t, dir, "state") != "saved\n" {
		t.Error("the server was stopped before it ended")
	}

	cmd, dir = server(t, `echo '{"id":2,"result":{}}'; sleep 30; echo saved > state`)
	start := time.Now()
	if _, err := codexlimit.Ask(t.Context(), cmd, "account/read", nil, codexlimit.Options{ExitWait: 100 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 15*time.Second || written(t, dir, "state") != "" {
		t.Errorf("a server that stays was not stopped: %v", took)
	}
}

// The end of the context cuts the wait for the exit, and the answer that came before it stays.
func TestAskExitWaitEndsWithTheContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	cmd, _ := server(t, `echo '{"id":2,"result":{}}'; sleep 30`)
	start := time.Now()
	got, err := codexlimit.Ask(ctx, cmd, "account/read", nil, codexlimit.Options{ExitWait: time.Minute})
	if err != nil || string(got) != "{}" {
		t.Fatalf("%s, %v", got, err)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("took %v", took)
	}
}
