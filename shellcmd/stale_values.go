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
}

func (t *valueTimes) change(assigned bool, names ...string) {
	if t.changed == nil {
		t.assigned, t.changed = make(map[string]int), make(map[string]int)
	}
	t.step++
	for _, name := range names {
		t.changed[name] = t.step
		if assigned {
			t.assigned[name] = t.step
		}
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
func (w *callWalker) staleNames(scripts map[string]string) (names []string) {
	for name := range scripts {
		if w.stale(name, make(map[string]bool)) {
			names = append(names, name)
		}
	}
	return names
}

// staleCopy reports whether call is one of first with stale values, and no others, in the place of their names.
func staleCopy(call Call, first []Call, names []string) bool {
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
func takesOnly(text string, names []string) bool {
	found, only := false, true
	nameWords(text, func(taken string, bare bool) {
		if !bare {
			found, only = true, only && slices.Contains(names, taken)
		}
	})
	return found && only
}
