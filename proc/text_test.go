//go:build linux

package proc

import (
	"math"
	"testing"
	"time"
)

func TestParseBootTimeText(t *testing.T) {
	got, err := ParseBootTime([]byte("cpu 1 2 3\nbtime 123\n"))
	if err != nil || !got.Equal(time.Unix(123, 0)) {
		t.Fatalf("ParseBootTime = %v, %v", got, err)
	}
	if _, err := ParseBootTime([]byte("btime x\n")); err == nil {
		t.Fatal("accepted invalid btime")
	}
}

func TestEachKeyedUint64FullRange(t *testing.T) {
	var got uint64
	err := EachKeyedUint64([]byte("usage_usec\t18446744073709551615\n"), func(_ []byte, value uint64) { got = value })
	if err != nil || got != math.MaxUint64 {
		t.Fatalf("EachKeyedUint64 = %d, %v", got, err)
	}
	if err := EachKeyedUint64([]byte("usage_usec -1\n"), func([]byte, uint64) {}); err == nil {
		t.Fatal("accepted negative unsigned value")
	}
}

func TestContainerID(t *testing.T) {
	id := "0123456789abcdef" + "0123456789abcdef" + "0123456789abcdef" + "0123456789abcdef"
	for _, unit := range []string{"docker-" + id + ".scope", "libpod-" + id + ".scope"} {
		if got, ok := ContainerID(unit); !ok || got != id {
			t.Errorf("ContainerID(%q) = %q, %v", unit, got, ok)
		}
	}
	if _, ok := ContainerID("docker-" + "A" + id[1:] + ".scope"); ok {
		t.Fatal("accepted non-lowercase hexadecimal ID")
	}
}

func TestParseCgroupPIDsSingleFile(t *testing.T) {
	got, err := ParseCgroupPIDs([]byte("7\n27\n"))
	if err != nil || len(got) != 2 || got[0] != 7 || got[1] != 27 {
		t.Fatalf("ParseCgroupPIDs = %v, %v", got, err)
	}
	if _, err := ParseCgroupPIDs([]byte("0\n27\n")); err == nil {
		t.Fatal("accepted nonpositive PID")
	}
}

func TestParseMemoryKBRequiresUnit(t *testing.T) {
	if got, err := ParseMemoryKB("42\tkB"); err != nil || got != 42 {
		t.Fatalf("ParseMemoryKB = %d, %v", got, err)
	}
	for _, value := range []string{"42", "42 KB", "42 kB extra"} {
		if _, err := ParseMemoryKB(value); err == nil {
			t.Errorf("ParseMemoryKB(%q) accepted", value)
		}
	}
}
