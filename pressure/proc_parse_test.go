package pressure

import "testing"

func TestProcRecordsRetainInput(t *testing.T) {
	data := []byte(" MemTotal: 1 kB\nMemTotal: 18446744073709551615 kB\nMemTotal: x kB\nMemTotal: 2 kB\n")
	var rows []ProcRecord
	ScanMeminfo(data, func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 4 || rows[0].State != Invalid || rows[1].Uint != ^uint64(0) || rows[1].State != Valid || rows[2].State != Invalid || rows[3].Uint != 2 {
		t.Fatalf("records = %+v", rows)
	}
}

func TestSwapAndDirtyUnusualInput(t *testing.T) {
	for _, s := range []string{
		" SwapTotal: 40 kB\nSwapFree: 10 kB\n",
		"SwapTotal: 40 kB\n SwapFree: 10 kB\n",
		"SwapTotal: 18014398509481984 kB\nSwapFree: 4503599627370496 kB\n",
	} {
		v, err := ParseSwapUsedPct(s)
		if err == nil && v != 75 {
			t.Errorf("%q: got %v, want 75 or error", s, v)
		}
	}
	v, err := ParseDirty("Dirty: 18014398509481984 kB\nWriteback: 0 kB\n")
	if err != nil || v != 17592186044416 {
		t.Errorf("large kB: %v %v", v, err)
	}
}

func TestProcScannerAllocations(t *testing.T) {
	cases := []struct {
		name  string
		scan  func([]byte, func(ProcRecord))
		input string
	}{
		{"loadavg", ScanLoadAvg, "1.00 2.00 3.00 4/100 123\n"},
		{"meminfo", ScanMeminfo, "MemTotal: 1234 kB\nHugePages_Total: 0\n"},
		{"psi", ScanPSI, "some avg10=0.01 avg60=2.00 avg300=3.00 total=5\nfull total=9\n"},
		{"vmstat", ScanVMStat, "pswpin 1\npswpout 2\npgmajfault 3\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.input)
			visit := func(ProcRecord) {}
			if n := testing.AllocsPerRun(1000, func() { tc.scan(data, visit) }); n != 0 {
				t.Fatalf("allocations = %v", n)
			}
		})
	}
}

func TestProcScannerPSIAndVM(t *testing.T) {
	var rows []ProcRecord
	ScanPSI([]byte("some avg300=x\nfull total=9007199254740993\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 4 || rows[1].State != Invalid || rows[3].State != Valid || rows[3].Uint != 9007199254740993 {
		t.Fatalf("PSI: %+v", rows)
	}
	rows = nil
	ScanVMStat([]byte("pswpin 7\npswpin x\npgmajfault 4\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 3 || rows[0].Uint != 7 || rows[1].State != Invalid || rows[2].Uint != 4 {
		t.Fatalf("vmstat: %+v", rows)
	}
}

func TestMeminfoRequiredAndUnitlessUnits(t *testing.T) {
	var rows []ProcRecord
	ScanMeminfo([]byte("SwapTotal: 4\nHugePages_Total: 4\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 2 || rows[0].State != Invalid || rows[1].State != Valid || rows[1].Uint != 4 {
		t.Fatalf("units: %+v", rows)
	}
}

func TestSwapRejectsMalformedUnitsAndNumbers(t *testing.T) {
	for _, s := range []string{"SwapTotal:1 MB\nSwapFree: 0 kB\n", "SwapTotal:NaN kB\nSwapFree: 0 kB\n", "SwapTotal: 40 kB\nSwapFree:10 MB\n"} {
		if v, err := ParseSwapUsedPct(s); err == nil {
			t.Errorf("%q: got %v without error", s, v)
		}
	}
}

func TestPSIRejectsNonFinite(t *testing.T) {
	for _, s := range []string{"some avg60=NaN\n", " some avg60=+Inf\n", "some avg60=-1\n"} {
		if v, err := ParsePSI(s); err == nil {
			t.Errorf("%q: got %v without error", s, v)
		}
	}
}

func TestPSIInvalidRowDelimiter(t *testing.T) {
	var rows []ProcRecord
	ScanPSI([]byte("some\tavg60=1.00\n"), func(r ProcRecord) { rows = append(rows, r) })
	if len(rows) != 2 || rows[0].State != Invalid || rows[1].State != Invalid || !rows[1].FloatOK || rows[1].Float != 1 {
		t.Fatalf("rows: %+v", rows)
	}
}
