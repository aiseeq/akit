package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	scriptTag = `<script src="updates.js"></script>`
	callTag   = `<script>Updates.watch()</script>`
)

// upd runs page-upd on a page whose only block has changed since the snapshot.
func upd(t *testing.T, args []string, block, tail string) (code int, stdout, stderr, page string) {
	t.Helper()
	dir := t.TempDir()
	file, snapshot := filepath.Join(dir, "page.html"), filepath.Join(dir, "snapshot.html")
	writeFile(t, file, []byte(block+tail))
	writeFile(t, snapshot, []byte(strings.Replace(block, "new", "old", 1)+tail))
	var out, errout bytes.Buffer
	code = run(append(args, file, snapshot), &out, &errout, time.Now)
	after, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errout.String(), string(after)
}

func TestMarksWithoutTheirScriptAreAnError(t *testing.T) {
	for _, c := range []struct {
		name, tail, insert string
		args               []string
	}{
		{name: "neither", insert: scriptTag + callTag},
		{name: "no call", tail: scriptTag, insert: callTag},
		{name: "no script", tail: callTag, insert: scriptTag + callTag},
		{name: "column", args: []string{"--column", ".page"}, insert: scriptTag + `<script>Updates.watch({ column: ".page" })</script>`},
		{name: "in an HTML comment", tail: `<!-- ` + scriptTag + callTag + ` -->`, insert: scriptTag + callTag},
		{name: "the call in comments", tail: scriptTag + "<script>// Updates.watch()\n/* Updates.watch() */</script>", insert: callTag},
		{name: "inline without a call", tail: "<script>// Updates.watch() starts it\nwindow.Updates = { watch };</script>", insert: callTag},
		{name: "in the text of the page", tail: `<p>` + "Updates.watch() of updates.js" + `</p>`, insert: scriptTag + callTag},
		{name: "in data", tail: `<script type="application/json">"Updates.watch()"</script>` + scriptTag, insert: callTag},
		{name: "in a script with src", tail: `<script src="updates.js">Updates.watch()</script>`, insert: callTag},
		{name: "another file", tail: `<script src="my-updates.js"></script>` + callTag, insert: scriptTag + callTag},
		{name: "deferred script", tail: `<script defer src="updates.js"></script>` + callTag, insert: scriptTag + callTag},
		{name: "deferred script without a call", tail: `<script defer src="updates.js"></script>`, insert: scriptTag + callTag},
		{name: "async script", tail: `<script async src="updates.js"></script>` + callTag, insert: scriptTag + callTag},
		{name: "the call before the script", tail: callTag + scriptTag, insert: callTag},
		{name: "the call in a string", tail: scriptTag + `<script>const hint = "Updates.watch()";</script>`, insert: callTag},
		{name: "the call in a template", tail: scriptTag + "<script>const hint = `Updates.watch()`;</script>", insert: callTag},
		{name: "a module before the deferred script", tail: `<script type="module">Updates.watch()</script><script defer src="updates.js"></script>`, insert: scriptTag + callTag},
		{name: "a module calls without the script", tail: `<script type="module">Updates.watch()</script>`, insert: scriptTag + callTag},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr, page := upd(t, c.args, `<main class="page"><p>new</p></main>`, c.tail)
			if code != 1 {
				t.Errorf("exit code = %d, want 1", code)
			}
			if !strings.HasSuffix(stderr, "\n"+c.insert+"\n") {
				t.Errorf("stderr = %q, want the last line %q", stderr, c.insert)
			}
			fixed := append(slices.Clone(c.args), filepath.Join(t.TempDir(), "page.html"))
			fixed = append(fixed, fixed[len(fixed)-1])
			writeFile(t, fixed[len(fixed)-1], []byte(page+c.insert))
			if _, err := execute(fixed, time.Now); err != nil {
				t.Errorf("after the insertion: %v", err)
			}
			if !strings.Contains(stdout, "помечено блоков: 1") || !strings.Contains(page, "data-upd=") {
				t.Errorf("the marks are not written: stdout %q, page %q", stdout, page)
			}
		})
	}
}

func TestMarksWithTheirScriptPass(t *testing.T) {
	for _, c := range []struct{ name, tail string }{
		{"both", scriptTag + callTag},
		{"path and version", `<script defer src="../js/updates.js?v=2#x"></script><script type="module">window.Updates?.watch({ column: "main" })</script>`},
		{"inline", "<script>// Updates.watch() starts it\n(() => { window.Updates = { watch, share }; })();</script>" + callTag},
		{"inline, one line", `<script>const home = "https://example.org"; window.Updates = { watch }; Updates.watch()</script>`},
		{"another type", `<script type="text/ecmascript" src="updates.js"></script><script type="Application/JavaScript">Updates.watch()</script>`},
		{"deferred script, call on an event", `<script defer src="updates.js"></script><script>addEventListener("load", () => Updates.watch())</script>`},
		{"deferred script, call of a module", `<script defer src="updates.js"></script><script type="module">Updates.watch()</script>`},
		{"a module before the script", `<script type="module">Updates.watch()</script>` + scriptTag},
		{"async script, call on an event", `<script async src="updates.js"></script><script>onload = () => Updates.watch()</script>`},
		{"a call too early and one in time", callTag + scriptTag + callTag},
		{"on load", `<script src="updates.js" onload="Updates.watch()"></script>`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if code, stdout, stderr, _ := upd(t, nil, `<main><p>new</p></main>`, c.tail); code != 0 || stderr != "" {
				t.Errorf("exit code = %d, stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
}

func TestACallBeforeTheColumnIsAnError(t *testing.T) {
	const block = `<head>` + scriptTag + callTag + `</head><main><p>new</p></main>`
	if code, _, stderr, _ := upd(t, nil, block, ""); code != 1 || !strings.HasSuffix(stderr, "\n"+callTag+"\n") {
		t.Errorf("exit code = %d, stderr %q", code, stderr)
	}
}

func TestAPageWithoutMarksNeedsNoScript(t *testing.T) {
	if code, _, stderr, _ := upd(t, nil, `<main><p>same</p></main>`, ""); code != 0 {
		t.Errorf("exit code = %d, stderr %q", code, stderr)
	}
}

func TestOldMarksNeedTheScriptAndPassOnceItIsThere(t *testing.T) {
	const block = `<main><p data-upd="2026-01-02T03:04+01:00">same</p></main>`
	code, stdout, _, page := upd(t, nil, block, "")
	if code != 1 || !strings.Contains(stdout, "помечено блоков: 0") || page != block {
		t.Errorf("without the script: exit code %d, stdout %q, page %q", code, stdout, page)
	}
	if code, _, stderr, _ := upd(t, nil, block, scriptTag+callTag); code != 0 {
		t.Errorf("with the script: exit code %d, stderr %q", code, stderr)
	}
}
