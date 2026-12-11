package shellcmd

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// A function that runs its arguments shows the program they name.
func TestFunctionRunsItsArguments(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want string // the calls through a function: path, name and arguments
	}{
		{`f() { "$@"; }; f rm -rf /a`, "f>rm -rf /a"},
		{`f() { $@; }; f rm /a`, "f>rm /a"},
		{`function f { "$@"; }; f rm /a`, "f>rm /a"},
		{`f() { "$@" || "$@"; }; f rm /a`, "f>rm /a"},
		{`f() { exec "$@"; }; f kill -9 1`, "f>exec kill -9 1; f exec>kill -9 1"},
		{`f() { command "$@"; }; f rm x`, "f>command rm x; f command>rm x"},
		{`f() { "$1" "${@:2}"; }; f rm -rf /a`, "f>rm -rf /a"},
		{`f() { "${1}" x; }; f rm y`, "f>rm x"},
		{`f() { eval "$*"; }; f rm x`, "f>eval rm x; f eval>rm x"},
		{`f() { sh -c "$1"; }; f "rm x" y`, "f>sh -c rm x; f sh -c>rm x"},
		{`function f { if true; then ( while read -r l; do "$@"; done ); fi; }; f rm x`, "f>rm x"},
		{`f() { timeout 5 nice -n 5 "$@"; }; f rm x`, "f>timeout 5 nice -n 5 rm x; f timeout nice>rm x"},
		{`f() { rm "$1"; }; f /a /b`, "f>rm /a"},
		{`f() { rm "$2"; }; f /a`, "f>rm"},
		// the arguments the body may have shifted off
		{`f() { n=$1; shift; "$@"; }; f 3 rm x`, "f>3 rm x; f>rm x"},
		{`f() { shift 2; "$@"; }; f 3 4 rm x`, "f>3 4 rm x; f>4 rm x; f>rm x"},
		{`f() { "$@"; shift; }; f rm x`, "f>rm x"},
		{`f() { for i in 1 2; do shift; done; "$@"; }; f 3 4 rm x`, "f>3 4 rm x; f>4 rm x; f>rm x; f>x"},
		{`f() { while read -r l; do echo; done; shift; "$@"; }; f 3 rm x`, "f>3 rm x; f>rm x"},
		{`f() { for i in 1 2; do for j in 1; do echo; done; shift; done; "$@"; }; f 3 4 rm x`, "f>3 4 rm x; f>4 rm x; f>rm x; f>x"},
		{`f() { while [ $# -gt 0 ]; do "$1" x; shift; done; }; f rm kill`, "f>rm x; f>kill x"},
		{`f() { shift -1; "$@"; }; f 3 rm x`, "f>3 rm x; f>rm x; f>x"},
		{`f() { shift "$n"; "$@"; }; f 3 rm x`, "f>3 rm x; f>rm x; f>x"},
		// functions through functions, before the definition, defined by other code
		{`g() { "$@"; }; f() { g "$@"; }; f rm x`, "g>$@; f>g rm x; f g>rm x"},
		{`g() { "$@"; }; g g rm x`, "g>g rm x; g g>rm x"},
		{`f() { f x "$@"; }; f rm`, "f>f x x $@; f f>f x x x $@; f>f x rm; f f>f x x rm"},
		{`d() { "$@"; }; c() { d "$@"; }; b() { c "$@"; }; a() { b "$@"; }; f() { a "$@"; }; f rm`, "f>a rm; f a>b rm; f a b>c rm; f a b c>d rm"},
		{`m() { f rm x; }; f() { "$@"; }; m`, "f>rm x"},
		{`eval 'f() { "$@"; }'; f rm x`, "f>rm x"},
		{`f() { g() { "$@"; }; }; f; g rm x`, "g>rm x"},
		// which definition a call runs is not known
		{`f() { "$@"; }; f() { echo "$@"; }; f rm x`, "f>rm x; f>echo rm x"},
		// words that are not arguments alone, and no arguments
		{`f() { echo "$@"; }; f rm x`, "f>echo rm x"},
		{`f() { "x$1"; echo "$1 y" "${@:1:2}" "${#}" "${1:-x}" "${1:2}" "$0" "$v"; }; f rm`, ""},
		{`f() { rm x; }; f y`, ""},
		{`f() { echo "$1"x; }; f y`, ""},
		{`f() { g() { rm "$1"; }; }; f y`, ""},
		// words that are no command where the arguments stand
		{`f() { "$@"; }; f if; f rm x`, "f>rm x"},
		{`f() { zsh -c "$1"; }; f 'echo $('; f 'rm x'`, "f>zsh -c echo $(; f>zsh -c rm x; f zsh -c>rm x"},
		{`"$@"; f rm x`, ""},
		// the values and the substitutions of the call
		{`f() { "$@"; }; x=rm; f $x y`, "f>rm y"},
		{`f() { "$@"; }; f $(rm x) y`, "f>$@ y"},
		{`f() { "$@"; }; sh -c 'f rm x'`, "sh -c f>rm x"},
	} {
		calls, err := Calls(tc.src)
		if err != nil {
			t.Errorf("Calls(%q): %v", tc.src, err)
			continue
		}
		var got []string
		for _, call := range calls {
			if slices.Contains(call.Via, "f") || slices.Contains(call.Via, "g") {
				got = append(got, strings.Join(call.Via, " ")+">"+strings.ReplaceAll(strings.TrimSpace(call.Name+" "+strings.Join(call.Args, " ")), `"`, ""))
			}
		}
		if text := strings.Join(got, "; "); text != tc.want {
			t.Errorf("Calls(%q):\n got %s\nwant %s", tc.src, text, tc.want)
		}
	}
}

// What functions do with their arguments takes nothing from the limits of the other scripts.
func TestFunctionArgumentsLeaveTheLimits(t *testing.T) {
	long := strings.Repeat("true; ", 100)
	for name, src := range map[string]string{
		"recursive definitions": func() (src string) {
			for i := range 8 {
				src += fmt.Sprintf("f() { f v%d \"$@\"; };", i)
			}
			return src + strings.Repeat("f true;", 100) + "bash -c 'rm /a'"
		}(),
		"expansion":     `f() { eval "$1"; }; x='` + long + `'; y='rm /a; ` + long + `'; ` + strings.Repeat(`f "$x"; `, 20) + `eval "$y"`,
		"same commands": `f() { ` + strings.Repeat(`echo "$@"; `, 20) + `"$@"; }; ` + strings.Repeat("f true; ", 100) + `f rm /a`,
	} {
		calls, err := Calls(src)
		if err != nil || !slices.ContainsFunc(calls, func(call Call) bool { return call.Name == "rm" }) {
			t.Errorf("%s: no rm among %d calls: %v", name, len(calls), err)
		}
	}
}

// Past the limit the arguments are not even put together: 8000 times of that is a gigabyte.
func TestFunctionArgumentsStopAtTheLimit(t *testing.T) {
	src := `n=8000; f() { shift "$n"; "$@"; }; f ` + strings.Repeat("x ", 8000) + "rm /a"
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := Calls(src); err != nil {
		t.Error(err)
	}
	runtime.ReadMemStats(&after)
	if spent := (after.TotalAlloc - before.TotalAlloc) >> 20; spent > 300 {
		t.Errorf("%d MiB allocated", spent)
	}
}

// The place of the program is the place of the argument; a word of the body has none.
func TestFunctionArgumentPlace(t *testing.T) {
	src := "f() {\n  sudo \"$@\"\n}\nfor i in 1 2; do\n  f rm 'a\nb' & done"
	calls, err := Calls(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if !slices.Contains(call.Via, "f") {
			continue
		}
		want := -1
		if call.Name == "rm" {
			want = strings.Index(src, "rm 'a")
		}
		if call.Offset != want || call.Line != 5 || !call.Loop || !call.Background {
			t.Errorf("%s: offset %d, want %d; line %d, loop %t, background %t", call.Name, call.Offset, want, call.Line, call.Loop, call.Background)
		}
	}
}
