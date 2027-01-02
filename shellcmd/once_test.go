package shellcmd

import (
	"strings"
	"testing"
)

// A wrapper whose program is itself a wrapper gives each command once, with every step of the way to it in Via.
func TestNestedWrapperGivesEachCommandOnce(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]string{
		`exec graft exec --heavy -- go test ./x`:    `>exec graft exec --heavy -- go test ./x|exec>graft exec --heavy -- go test ./x|exec graft exec>go test ./x`,
		`xargs graft exec -- go test ./x`:           `>xargs graft exec -- go test ./x|xargs>graft exec -- go test ./x|xargs graft exec>go test ./x`,
		`timeout 5 graft exec -- go test ./x`:       `>timeout 5 graft exec -- go test ./x|timeout>graft exec -- go test ./x|timeout graft exec>go test ./x`,
		`parallel graft exec -- go test ::: a`:      `>parallel graft exec -- go test ::: a|parallel>graft exec -- go test a|parallel graft exec>go test a`,
		`find . -exec sh -c 'go test "$1"' _ {} \;`: `>find . -exec sh -c go test "$1" _ {} ;|find -exec>sh -c go test "$1" _ {}|find -exec sh -c>go test "$1"`,
		`find . -exec graft exec -- go test {} \;`:  `>find . -exec graft exec -- go test {} ;|find -exec>graft exec -- go test {}|find -exec graft exec>go test {}`,
		`flock l find . -exec sh -c 'rm x' \;`:      `>flock l find . -exec sh -c rm x ;|flock>find . -exec sh -c rm x ;|flock find -exec>sh -c rm x|flock find -exec sh -c>rm x`,
		`parallel bash -c 'rm x' ::: a`:             `>parallel bash -c rm x ::: a|parallel>bash -c rm x a|parallel bash -c>rm x`,
		// The words after the text of env -S lose their quotes: the entry with the whole words stays.
		`setsid env -S 'A=1' bash -c 'rm x'`: `>setsid env -S A=1 bash -c rm x|setsid>bash -c rm x|setsid bash -c>rm x|setsid>env -S A=1 bash -c rm x|setsid env>bash -c rm x|setsid env bash -c>rm`,
		// No rule tells what these run: the words are still looked through.
		`flock --new-option l graft exec -- go test`:   `>flock --new-option l graft exec -- go test|flock exec>go test`,
		`find . $ACTION sh -c 'rm x' \;`:               `>find . $ACTION sh -c rm x ;|find>sh -c rm x ;|find sh -c>rm x`,
		`nohup exec tool run -- rm x`:                  `>nohup exec tool run -- rm x|nohup exec>rm x|nohup exec>tool run -- rm x`,
		`find . -exec sh s.sh sh -c 'rm x' \;`:         `>find . -exec sh s.sh sh -c rm x ;|find -exec>sh s.sh sh -c rm x|find>sh -c rm x ;|find sh -c>rm x`,
		`su sh bash -c 'rm x'`:                         `>su sh bash -c rm x|su>bash -c rm x|su bash -c>rm x|su>sh bash -c rm x`,
		`command exec tool run -- docker exec c -- ls`: `>command exec tool run -- docker exec c -- ls|command exec>docker exec c -- ls|command exec docker exec>ls|command exec>tool run -- docker exec c -- ls|command exec tool exec>ls`,
		// What echo prints runs nothing.
		`flock l echo sh -c 'rm x'`: `>flock l echo sh -c rm x|flock>echo sh -c rm x`,
		`tool sh -c 'rm x'`:         `>tool sh -c rm x|tool>sh -c rm x|tool sh -c>rm x`,
	} {
		calls, err := Calls(src)
		if err != nil {
			t.Errorf("%s: %v", src, err)
		}
		var got []string
		for _, c := range calls {
			got = append(got, strings.Join(c.Via, " ")+">"+strings.Join(append([]string{c.Name}, c.Args...), " "))
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%s:\n got %s\nwant %s", src, strings.Join(got, "\n     "), want)
		}
	}
}
