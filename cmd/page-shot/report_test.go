package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// The report joins the windows: the frames of all, the findings of each theme, one note for the whole page. A window
// that failed makes the exit code 1 whatever the others found.
func TestReportWindows(t *testing.T) {
	window := func(frame string, lay layout) windowShot {
		return windowShot{lay: lay, log: &shotLog{lines: []shotLine{{text: frame + "\n"}}}}
	}
	tips := &titleTips{Count: 1, Samples: []titleTip{{Selector: "b#tip", Text: "tip"}}}
	calm := layout{themes: []themeLayout{{theme: "light"}, {theme: "dark"}}, titles: tips}
	report := func(shots ...windowShot) (string, string, error) {
		var stdout, stderr bytes.Buffer
		err := reportWindowsTo(shots, &stdout, &stderr)
		return stdout.String(), stderr.String(), err
	}
	names := make([]string, len(viewports))
	for i, vp := range viewports {
		names[i] = vp.name()
	}

	out, notes, err := report(window("a", calm), window("b", calm), window("c", calm), window("d", calm))
	if out != "a\nb\nc\nd\n" || err != nil || exitCode(err) != 0 {
		t.Errorf("no findings: %q, %v", out, err)
	}
	if strings.Count(notes, "b#tip") != 1 || strings.Contains(notes, "Gazette") {
		t.Errorf("no findings: notes %q", notes)
	}

	for _, tc := range []struct {
		kind  error
		found themeLayout
	}{
		{errOverflow, themeLayout{overflow: &overflow{ScrollWidth: 1500, ClientWidth: 1440}}},
		{errOverlap, themeLayout{overlap: &overlapResult{Findings: []overlapFinding{{Kind: "x", Selector: "p", Text: "p"}}}}},
		{errAlign, themeLayout{align: &alignResult{Pairs: []alignPair{{}}}}},
		{errFonts, themeLayout{fonts: &fontResult{Violations: []fontViolation{{Selector: "p", Text: "p", Family: "Georgia"}}}}},
	} {
		light, dark := tc.found, tc.found
		light.theme, dark.theme = "light", "dark"
		_, notes, err := report(window("a", layout{themes: []themeLayout{light}, gazetteMissing: true}), window("b", layout{themes: []themeLayout{{theme: "light"}, dark}}), window("c", calm), window("d", calm))
		if !errors.Is(err, tc.kind) || exitCode(err) != 2 || !strings.HasSuffix(err.Error(), " "+names[0]+", "+names[1]+"-dark") {
			t.Errorf("%v: exit %d, %v", tc.kind, exitCode(err), err)
		}
		if !strings.Contains(notes, names[1]+"-dark") || strings.Count(notes, "Gazette") == 0 {
			t.Errorf("%v: notes %q", tc.kind, notes)
		}
		failed := window("d", layout{})
		failed.err = errors.New("tab is gone")
		out, _, err := report(window("a", layout{themes: []themeLayout{light}}), window("b", calm), window("c", calm), failed)
		if out != "a\nb\nc\nd\n" || err == nil || exitCode(err) != 1 || !strings.Contains(err.Error(), names[3]+": tab is gone") {
			t.Errorf("%v and a failed window: exit %d, %q, %v", tc.kind, exitCode(err), out, err)
		}
	}
}
