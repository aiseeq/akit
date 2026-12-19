package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/shellcmd"
)

// A statement of a redirection alone has no command: it is passed over and the calls around it keep their place in
// the chain.
func TestRedirectionAloneInAttribution(t *testing.T) {
	for _, tc := range []struct {
		command         string
		final, andFinal bool
	}{
		{"> out.log; tl x", true, false},
		{"cd /a\n: > a\n> out.log\ntl x", true, false},
		{"tl x\n> out.log", false, false},
		{"> out.log && tl x", false, true},
		{"(> out.log; tl x)", true, false},
		{"{ > out.log; tl x; }", true, false},
		{"time > out.log; tl x", true, false},
		{"! > out.log; tl x", true, false},
		{"> out.log | tl x", true, false},
		{"tl x | > out.log", false, false},
		{"for i in 1; do > out.log; tl x; done", true, false},
		{"if > out.log; then tl x; fi", true, false},
		{"f() { > out.log; }; tl x", true, false},
		{"bash -c '> out.log; tl x'", true, false},
		{"<<E\nbody\nE\ntl x", true, false},
	} {
		calls, err := shellcmd.Find(tc.command, "tl")
		if err != nil || len(calls) != 1 {
			t.Fatalf("Find(%q) = %#v, %v; want one call", tc.command, calls, err)
		}
		flow, ok := commandCallFlow(tc.command, calls[0])
		if !ok || flow.final != tc.final || flow.andFinal != tc.andFinal {
			t.Errorf("commandCallFlow(%q) = %+v, %t; want final %t, andFinal %t", tc.command, flow, ok, tc.final, tc.andFinal)
		}
	}
}
