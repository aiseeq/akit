package shellcmd

import "slices"

// A value keeps the text of its assignment, so after `root=$PWD; cd /x` its $PWD names another folder than the shell
// took. A further read that puts such a value in a script adds a call the script does not make. It is left out when
// the first read has the same command with the name itself, $root; any other call stays, since only it shows the program.

// maxStaleNames bounds the names one value is looked through for; past it the value counts as current, as before.
const maxStaleNames = 64

// valueTimes are the steps of the walk at which each name was last given a value and last changed.
type valueTimes struct {
	step              int
	assigned, changed map[string]int
	undo              []nameTimes
}

// nameTimes are the steps of one name before a change, for the end of a part that leaves this shell as it was.
type nameTimes struct {
	name              string
	assigned, changed int
}

// back takes back the changes made since undo had mark entries: a cd in a subshell moves no folder outside it.
func (t *valueTimes) back(mark int) {
	for i := len(t.undo) - 1; i >= mark; i-- {
		u := t.undo[i]
		t.assigned[u.name], t.changed[u.name] = u.assigned, u.changed
	}
	t.undo = t.undo[:mark]
}

func (t *valueTimes) change(assigned bool, names ...string) {
	if t.changed == nil {
		t.assigned, t.changed = make(map[string]int), make(map[string]int)
	}
	t.step++
	for _, name := range names {
		t.undo = append(t.undo, nameTimes{name, t.assigned[name], t.changed[name]})
		t.changed[name] = t.step
		if assigned {
			t.assigned[name] = t.step
		}
	}
}

// command notes what a command changes by itself.
func (t *valueTimes) command(name string) {
	if name == "cd" || name == "pushd" || name == "popd" {
		t.change(false, "PWD", "OLDPWD")
	}
}

// stale reports whether a name that the value of name takes may have changed since.
func (w *callWalker) stale(name string, seen map[string]bool) (stale bool) {
	seen[name] = true
	times := &w.budget.possible.times
	nameWords(w.vars[name], func(taken string, bare bool) {
		if stale || bare || seen[taken] || len(seen) >= maxStaleNames {
			return
		}
		stale = times.changed[taken] > times.assigned[name] || w.stale(taken, seen)
	})
	return stale
}

// staleNames are the names of scripts with such a value.
func (w *callWalker) staleNames(scripts map[string]string) map[string]bool {
	names := make(map[string]bool)
	for name := range scripts {
		if w.stale(name, make(map[string]bool)) {
			names[name] = true
		}
	}
	return names
}

// staleCopy reports whether call is one of first with stale values, and no others, in the place of their names.
func staleCopy(call Call, first []Call, names map[string]bool) bool {
	if len(names) == 0 || call.Offset < 0 {
		return false
	}
	for i := range first {
		other := &first[i]
		if call.Offset == other.Offset && call.Name == other.Name && slices.Equal(call.Via, other.Via) &&
			slices.EqualFunc(call.Args, other.Args, func(arg, named string) bool { return arg == named || takesOnly(named, names) }) {
			return true
		}
	}
	return false
}

// takesOnly reports whether text takes the value of a name and all the names it takes are in names. A current value
// beside a stale one is worth a call: $root/$dir may show the folder that is removed.
func takesOnly(text string, names map[string]bool) bool {
	found, only := false, true
	nameWords(text, func(taken string, bare bool) {
		if !bare {
			found, only = true, only && names[taken]
		}
	})
	return found && only
}
