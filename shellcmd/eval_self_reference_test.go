package shellcmd

import (
	"reflect"
	"testing"
)

func TestEvalSelfReference(t *testing.T) {
	calls, err := Calls("V=$(eval echo $V); sudo ls")
	if err != nil {
		t.Fatalf("Calls returned error: %v", err)
	}
	seen := map[string]bool{}
	sawSudoLS := false
	for _, call := range calls {
		seen[call.Name] = true
		if call.Name == "echo" && !reflect.DeepEqual(call.Args, []string{"$V"}) {
			t.Errorf("echo args = %#v, want []string{\"$V\"}", call.Args)
		}
		if call.Name == "sudo" && len(call.Args) > 0 && call.Args[0] == "ls" {
			sawSudoLS = true
		}
	}
	for _, name := range []string{"eval", "echo", "sudo"} {
		if !seen[name] {
			t.Errorf("missing %s call: %+v", name, calls)
		}
	}
	if !sawSudoLS {
		t.Fatalf("missing sudo ls call: %+v", calls)
	}
}

func TestAssignmentOnlyCallsExpandAndApplyAssignmentsInOrder(t *testing.T) {
	t.Run("later assignment sees previous assignment", func(t *testing.T) {
		calls, err := Calls(`a=1 b=$(eval "$a")`)
		if err != nil {
			t.Fatalf("Calls returned error: %v", err)
		}
		for _, call := range calls {
			if call.Name == "1" && reflect.DeepEqual(call.Via, []string{"eval"}) {
				return
			}
		}
		t.Fatalf("eval did not see a=1: %+v", calls)
	})

	t.Run("each assignment applies before the next value expands", func(t *testing.T) {
		calls, err := Calls(`a='echo ok'; a='kill 1' b=$(eval "$a") c=$c`)
		if err != nil {
			t.Fatalf("Calls returned error: %v", err)
		}
		for _, call := range calls {
			if call.Name == "kill" {
				return
			}
		}
		t.Fatalf("missing kill call: %+v", calls)
	})
}
