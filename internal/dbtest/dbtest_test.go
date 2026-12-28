package dbtest

import (
	"net"
	"net/url"
	"os"
	"strconv"
	"testing"
)

// The packages are tested side by side: a port the system gives out would come to a server of another package, and that
// server would get the requests meant for no database.
func TestAddressIsNotGivenToOthers(t *testing.T) {
	for _, name := range []string{"XDG_STATE_HOME", "TL_CLICKHOUSE_URL", "TL_BACKEND"} {
		t.Setenv(name, "") // put back after the test
	}
	cleanup, err := Isolate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	u, err := url.Parse(os.Getenv("TL_CLICKHOUSE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	if port, err := strconv.Atoi(u.Port()); err != nil || port <= 0 || port >= 1024 {
		t.Errorf("port of %s: %v, want one below those given out", u, err)
	}
	if c, err := net.Dial("tcp", u.Host); err == nil {
		_ = c.Close()
		t.Errorf("something answers at %s", u)
	}
}
