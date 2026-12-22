package pressure

import (
	"math"
	"testing"
)

func TestInvalidSwapPages(t *testing.T) {
	for _, s := range []string{"pswpin\t-4\npswpout 1\n", "pswpin -4 extra\npswpout 1\n", "pswpin 1 000\npswpout 2\n", "pswpin 1 pswpout 100\npswpin 3\n", "pswpin 1\npswpin\t4\n"} {
		if n, err := ParseSwapPages(s); err == nil {
			t.Errorf("%q: got %d without error", s, n)
		}
	}
}
func TestSwapPageOverflowBoundary(t *testing.T) {
	n, err := ParseSwapPages("pswpin 9223372036854775807\npswpout 0\n")
	if err != nil || n != math.MaxInt64 {
		t.Fatalf("max = %d, %v", n, err)
	}
	if n, err := ParseSwapPages("pswpin 9223372036854775807\npswpout 1\n"); err == nil {
		t.Fatalf("overflow = %d without error", n)
	}
}
func TestIOMalformedFieldBeforeValue(t *testing.T) {
	for _, input := range []string{"some avg10 avg10=3.00\nfull total=9\n", "some avg10\nsome avg10=3.00\nfull total=9\n", " some avg10=x\nsome avg10=3.00\nfull total=9\n"} {
		m, _ := fakeProc(t, map[string]string{"pressure/io": input})
		got, err := m.readIO()
		if err != nil || got.some != 3 || got.total != 9 {
			t.Errorf("%q: %+v %v", input, got, err)
		}
	}
	m, _ := fakeProc(t, map[string]string{"pressure/io": "some avg10=7.00\nfull\ttotal=-9\n"})
	if v, err := m.readIO(); err == nil {
		t.Errorf("negative total: %+v", v)
	}
}
func TestSwapUsedBounds(t *testing.T) {
	for in, want := range map[string]float64{
		"SwapTotal: 40 kB\nSwapFree: 40 kB\n": 0,
		"SwapTotal: 40 kB\nSwapFree: 50 kB\n": 0,
		"SwapTotal: 0 kB\nSwapFree: 0 kB\n":   0,
		"SwapTotal: 40 kB\nSwapFree: 30 kB\n": 25,
	} {
		if v, err := ParseSwapUsedPct(in); err != nil || v != want {
			t.Errorf("%q: %v, %v; want %v", in, v, err, want)
		}
	}
	for _, s := range []string{"SwapTotal: 40 kB\nSwapFree:50 kB\n", "SwapTotal:40 kB\nSwapFree: 50 kB\n"} {
		if v, err := ParseSwapUsedPct(s); err == nil {
			t.Errorf("%q: %v without error", s, v)
		}
	}
}

func TestPSISkipsRowWithLeadingSpace(t *testing.T) {
	if v, err := ParsePSI(" some avg60=99.00\nsome avg60=3.00\n"); err != nil || v != 3 {
		t.Errorf("got %v, %v; want 3", v, err)
	}
}

func TestPSIMarkerAndMalformedKey(t *testing.T) {
	var rows []ProcRecord
	ScanPSI([]byte("some total=42\nfull total=9 =1.00\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 5 || rows[4].State != Invalid || rows[4].Key == nil || rows[2].Key != nil || !rows[2].Row || rows[4].Row || !rows[4].HasValue {
		t.Fatalf("rows: %+v", rows)
	}
}
func TestVMStatMissingIsInvalid(t *testing.T) {
	var rows []ProcRecord
	ScanVMStat([]byte("pswpin\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 1 || string(rows[0].Key) != "pswpin" || rows[0].State != Invalid {
		t.Fatalf("records: %+v", rows)
	}
}
func TestStrictSeparators(t *testing.T) {
	for _, input := range []string{"pswpin\t7\n", "\u00a0pswpin 1\n"} {
		var rows []ProcRecord
		ScanVMStat([]byte(input), func(r ProcRecord) { rows = append(rows, r) })
		if len(rows) != 1 || rows[0].State != Invalid {
			t.Errorf("%q: %+v", input, rows)
		}
	}
	var rows []ProcRecord
	ScanMeminfo([]byte("SwapTotal:40 kB\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 1 || rows[0].State != Invalid {
		t.Errorf("meminfo: %+v", rows)
	}
}

func TestBarePSIFieldBeforeValue(t *testing.T) {
	v, err := ParsePSI("some avg60 avg60=3.00\n")
	if err != nil || v != 3 {
		t.Fatalf("got %v, %v", v, err)
	}
}

func TestPSIAllAverageRecords(t *testing.T) {
	input := "some avg10=0.00 avg300=1.25 total=9\nfull avg10=2.50 avg300=0.00 total=x\n"
	var found [2][3]bool
	ScanPSI([]byte(input), func(r ProcRecord) {
		if r.Row {
			return
		}
		row := 0
		if string(r.Kind) == "full" {
			row = 1
		}
		switch string(r.Key) {
		case "avg10":
			found[row][0] = r.HasValue && r.State == Valid
		case "avg300":
			found[row][1] = r.HasValue && r.State == Valid
		case "total":
			found[row][2] = r.HasValue && ((row == 0 && r.State == Valid) || (row == 1 && r.State == Invalid))
		}
	})
	for i := range found {
		for j := range found[i] {
			if !found[i][j] {
				t.Errorf("missing or incorrect PSI record %d/%d", i, j)
			}
		}
	}
}

func TestVMStatSeparateCounters(t *testing.T) {
	var rows []ProcRecord
	ScanVMStat([]byte("pswpin 7\npswpout 8\npgmajfault 4\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 3 || string(rows[0].Key) != "pswpin" || rows[0].Uint != 7 || string(rows[1].Key) != "pswpout" || rows[1].Uint != 8 || string(rows[2].Key) != "pgmajfault" || rows[2].Uint != 4 {
		t.Fatalf("records: %+v", rows)
	}
}

func TestMeminfoUnitState(t *testing.T) {
	var rows []ProcRecord
	ScanMeminfo([]byte("SwapTotal: 1 MB\nOtherKernelField: 1 MB\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 2 || rows[0].State != Invalid || rows[1].State != Invalid {
		t.Fatalf("wrong unit: %+v", rows)
	}
}
