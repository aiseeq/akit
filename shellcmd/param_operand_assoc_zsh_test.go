package shellcmd

import (
	"os/exec"
	"testing"
)

// assocSubscriptCases put <(…) in the operand of ${X:-word} in the subscript
// of an array. bash expands the subscript of an associative array as a word
// outside double quotes wherever the expansion stands, and that of an indexed
// one as arithmetic, in which the operand is text.
var assocSubscriptCases = []string{
	"declare -A a; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a\necho \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; echo ${a[${X:-<(mark 101)}]}",
	"typeset -A a; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -rA a; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A -g a; echo \"${a[${X:-<(mark 101)}]}\"",
	"f() { local -A a; echo \"${a[${X:-<(mark 101)}]}\"; }; f",
	"declare -A a=([k]=v); echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; a=(); echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; echo \"${a[x${X:-<(mark 101)}]}\"",
	"declare -A a; echo \"${a[${X:-x<(mark 101)}]}\"",
	"declare -A a; echo \"${!a[${X:-<(mark 101)}]}\"",
	"declare -A a; echo \"${a[${X:-<(mark 101)}]:-y}\"",
	"declare -A a; x=\"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; echo \"${a[${X:-${Y:-<(mark 101)}}]}\"",
	"b=(1); declare -A a; echo \"${b[${a[${X:-<(mark 101)}]}]}\"",
	"declare -A a; echo \"$(( ${a[${X:-<(mark 101)}]} ))\"",
	"declare -A a; echo $(( a[${X:-<(mark 101)}] ))",
	"declare -A a; cat <<EOF\n${a[${X:-<(mark 101)}]}\nEOF",
	"declare -A a; cat <<< \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; bash <<< \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; bash <<EOF\necho \"${a[${X:-<(mark 101)}]}\"\nEOF",
	"bash -c 'declare -A a; echo \"${a[${X:-<(mark 101)}]}\"'",
	"declare -A a; eval 'echo \"${a[${X:-<(mark 101)}]}\"'",
	"declare -A a; for i in 1; do echo \"${a[${X:-<(mark 101)}]}\"; done",
	"declare -A a; echo \"${a[${X:-<(mark 101)}]}\" & wait",
	// A declaration the text does not show as one leaves the type unknown, so
	// does a nameref: a[k]=v and a=([k]=v) fill an associative array too.
	"echo 'declare -A a' > lib; source ./lib; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"echo 'declare -A a' > lib; . ./lib; a=([k]=v); echo \"${a[${X:-<(mark 101)}]}\"",
	". <(echo 'declare -A a'); a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"eval 'declare -A a'; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"eval declare -A a; a=([k]=v); echo \"${a[${X:-<(mark 101)}]}\"",
	"builtin declare -A a; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"builtin typeset -A a; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"f() { a[k]=v; }; builtin readonly -A 'a=([k]=v)'; echo \"${a[${X:-<(mark 101)}]}\"",
	"f() { a[k]=v; }; \\readonly -A 'a=([k]=v)'; echo \"${a[${X:-<(mark 101)}]}\"",
	"\\declare -A a; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"d=declare; command $d -A a; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"trap 'declare -A a' DEBUG; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"command declare -A a; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"f() { builtin local -A a; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"; }; f",
	"d=declare; $d -A a; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A \"a\"; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A 'a'; a=([k]=v); echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A \"a=()\"; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A \"a[k]\"; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"readonly -A a=([k]=v); echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A b; declare -n a=b; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"f() { declare -A b; local -n a=b; a=([k]=v); echo \"${a[${X:-<(mark 101)}]}\"; }; f",
	"declare -n r=a; declare -A r; a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; eval 'a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"'",
	"bash -c :; declare -A a; eval 'a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"'",
	"declare -A a; read -a a <<< x; echo \"${a[${X:-<(mark 101)}]}\"",
	// Quoted or escaped, <(…) is text; so is the operand of ${#a[…]}.
	"declare -A a; echo \"${a[\"${X:-<(mark 101)}\"]}\"",
	"declare -A a; echo \"${a[${X:-'<(mark 101)'}]}\"",
	"declare -A a; echo \"${a[${X:-\\<(mark 101)}]}\"",
	"declare -A a; echo \"${#a[${X:-<(mark 101)}]}\"",
	// The subscript of an array the script makes indexed is arithmetic.
	"a=(1); echo \"${a[${X:-<(mark 101)}]}\"",
	"a+=(1); echo \"${a[${X:-<(mark 101)}]}\"",
	"a[0]=1; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -a a; echo \"${a[${X:-<(mark 101)}]}\"",
	"typeset -a a; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare -a a \"A\"; echo \"${a[${X:-<(mark 101)}]}\"",
	"declare a[0]; echo \"${a[${X:-<(mark 101)}]}\"",
	"f() { local -a a; echo \"${a[${X:-<(mark 101)}]}\"; }; f",
	"readonly -a a; echo \"${a[${X:-<(mark 101)}]}\"",
	"readarray -t a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"",
	"mapfile a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"",
	"mapfile -d '' -t a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"",
	"mapfile -- a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"",
	"mapfile -n 1 a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"",
	"mapfile -n1 a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"",
	"mapfile -t -- < /dev/null; echo \"${MAPFILE[${X:-<(mark 101)}]}\"",
	"mapfile < /dev/null; echo \"${MAPFILE[${X:-<(mark 101)}]}\"",
	"read -ra a <<< x; echo \"${a[${X:-<(mark 101)}]}\"",
	"read -r -a a <<< x; echo \"${a[${X:-<(mark 101)}]}\"",
	"read -ar a <<< x; echo \"${r[${X:-<(mark 101)}]}\"",
	"read -p '' -a a <<< x; echo \"${a[${X:-<(mark 101)}]}\"",
	"read -t 1 -a a <<< x; echo \"${a[${X:-<(mark 101)}]}\"",
	"read -raa <<< x; echo \"${a[${X:-<(mark 101)}]}\"",
	// The shell that reads the string does not see the subscript again.
	"a=(1); bash <<< \"${a[${X:-<(mark 101)}]}\"",
	"declare -A a; bash -c 'a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"'",
	"X=0; a=(1); bash <<< \"${a[${X:-<(mark 101)}]/1/<(mark 102)}\"",
	"a=(1); declare -A b; echo \"${b[${X:-<(mark 102)}]}\"; echo \"${a[${X:-<(mark 101)}]}\"",
}

func TestFindAssocSubscriptProcessSubstitution(t *testing.T) {
	none := []string{}
	checkMarkCalls(t, assocSubscriptCases, map[string][]string{
		"declare -A a; echo \"${a[\"${X:-<(mark 101)}\"]}\"":                                      none,
		"declare -A a; echo \"${a[${X:-'<(mark 101)'}]}\"":                                        none,
		"declare -A a; echo \"${a[${X:-\\<(mark 101)}]}\"":                                        none,
		"declare -A a; echo \"${#a[${X:-<(mark 101)}]}\"":                                         none,
		"a=(1); echo \"${a[${X:-<(mark 101)}]}\"":                                                 none,
		"a+=(1); echo \"${a[${X:-<(mark 101)}]}\"":                                                none,
		"a[0]=1; echo \"${a[${X:-<(mark 101)}]}\"":                                                none,
		"declare -a a; echo \"${a[${X:-<(mark 101)}]}\"":                                          none,
		"typeset -a a; echo \"${a[${X:-<(mark 101)}]}\"":                                          none,
		"declare -a a \"A\"; echo \"${a[${X:-<(mark 101)}]}\"":                                    none,
		"a=(1); bash <<< \"${a[${X:-<(mark 101)}]}\"":                                             none,
		"declare -A a; bash -c 'a[k]=v; echo \"${a[${X:-<(mark 101)}]}\"'":                        none,
		"X=0; a=(1); bash <<< \"${a[${X:-<(mark 101)}]/1/<(mark 102)}\"":                          {"102"},
		"declare a[0]; echo \"${a[${X:-<(mark 101)}]}\"":                                          none,
		"f() { local -a a; echo \"${a[${X:-<(mark 101)}]}\"; }; f":                                none,
		"readonly -a a; echo \"${a[${X:-<(mark 101)}]}\"":                                         none,
		"readarray -t a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"":                            none,
		"mapfile a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"":                                 none,
		"mapfile -d '' -t a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"":                        none,
		"mapfile < /dev/null; echo \"${MAPFILE[${X:-<(mark 101)}]}\"":                             none,
		"read -ra a <<< x; echo \"${a[${X:-<(mark 101)}]}\"":                                      none,
		"read -r -a a <<< x; echo \"${a[${X:-<(mark 101)}]}\"":                                    none,
		"read -ar a <<< x; echo \"${r[${X:-<(mark 101)}]}\"":                                      none,
		"read -p '' -a a <<< x; echo \"${a[${X:-<(mark 101)}]}\"":                                 none,
		"mapfile -- a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"":                              none,
		"mapfile -n 1 a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"":                            none,
		"mapfile -n1 a < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"":                             none,
		"mapfile -t -- < /dev/null; echo \"${MAPFILE[${X:-<(mark 101)}]}\"":                       none,
		"read -t 1 -a a <<< x; echo \"${a[${X:-<(mark 101)}]}\"":                                  none,
		"read -raa <<< x; echo \"${a[${X:-<(mark 101)}]}\"":                                       none,
		"a=(1); declare -A b; echo \"${b[${X:-<(mark 102)}]}\"; echo \"${a[${X:-<(mark 101)}]}\"": {"102"},
	})
}

func TestFindAssocSubscriptProcessSubstitutionMatchesBash(t *testing.T) {
	compareMarkRunsWithBash(t, assocSubscriptCases)
}

// TestFindUnknownArraySubscriptProcessSubstitution checks the subscript of an
// array whose type the text does not tell: it may be associative, declared
// where the text does not show, so the <(…) of the operand is reported.
func TestFindUnknownArraySubscriptProcessSubstitution(t *testing.T) {
	checkMarkCalls(t, []string{
		"echo \"${a[${X:-<(mark 101)}]}\"",
		"source ./lib; echo \"${a[${X:-<(mark 101)}]}\"",
		"declare -A \"$n\"; a=(1); echo \"${a[${X:-<(mark 101)}]}\"",
		"declare -A \"$n\"; declare -a a; echo \"${a[${X:-<(mark 101)}]}\"",
		"n='-A a'; declare $n; a=(1); echo \"${a[${X:-<(mark 101)}]}\"",
		"declare -i a; echo \"${a[${X:-<(mark 101)}]}\"",
		"a=(1); bash -c 'echo \"${a[${X:-<(mark 101)}]}\"'",
		"(( ${a[${X:-<(mark 101)}]} ))",
		// Only read -a, readarray and mapfile tell an array, the last MAPFILE
		// without a name.
		"read a <<< x; echo \"${a[${X:-<(mark 101)}]}\"",
		"read -a; echo \"${a[${X:-<(mark 101)}]}\"",
		"mapfile -n; echo \"${a[${X:-<(mark 101)}]}\"",
		"mapfile -t < /dev/null; echo \"${a[${X:-<(mark 101)}]}\"",
		"read -a \"$n\"; echo \"${a[${X:-<(mark 101)}]}\"",
		"mapfile \"$n\"; echo \"${a[${X:-<(mark 101)}]}\"",
		"read -pa b <<< x; echo \"${b[${X:-<(mark 101)}]}\"",
		"read -r <<< x; echo \"${MAPFILE[${X:-<(mark 101)}]}\"",
	}, nil)
}

// zshEqualsCases put the =(…) of zsh in the operand of a parameter expansion
// of a script zsh runs. zsh runs it outside double quotes; bash, which reads
// it as text, does not.
var zshEqualsCases = []string{
	"zsh -c 'echo ${X:-=(mark 101)}'",
	"zsh -c 'echo ${X-=(mark 101)}'",
	"zsh -c 'echo x${X:-=(mark 101)}'",
	"zsh -c 'echo ${X:-=(mark 101)x}'",
	"zsh -c 'X=abc; echo ${X/a/=(mark 101)}'",
	"zsh -c 'echo ${X:-${Y:-=(mark 101)}}'",
	"zsh -c 'x=${X:-=(mark 101)}'",
	"zsh -c 'cat <<< ${X:-=(mark 101)}'",
	"zsh -c 'for i in 1; do echo ${X:-=(mark 101)}; done'",
	"zsh -c 'echo ${X:-=(echo a; mark 101)}'",
	"zsh -c 'echo ${X:-a${Y:-=(mark 101)}}'",
	"zsh -c 'X=abc; echo ${X//a/=(mark 101)}'",
	"zsh -c '[ ${X:-=(mark 101)} ]'",
	"zsh -c '[[ $(echo ${X:-=(mark 101)}) ]]'",
	"zsh -c 'case x in x) echo ${X:-=(mark 101)} ;; esac'",
	"zsh -c 'eval \"echo \\${X:-=(mark 101)}\"'",
	"env zsh -fc 'echo ${X:-=(mark 101)}'",
	"bash -c 'zsh -c \"echo \\${X:-=(mark 101)}\"'",
	"zsh <<< 'echo ${X:-=(mark 101)}'",
	"zsh <<< ${X:-=(mark 101)}",
	"zsh <<< \"${X:-=(mark 101)}\"",
	"zsh <<'EOF'\necho ${X:-=(mark 101)}\nEOF",
	"zsh <<EOF\necho ${X:-=(mark 101)}\nEOF",
	"echo 'echo ${X:-=(mark 101)}' | zsh",
	// The value of the word given to zsh is its script.
	"zsh -c \"${X:-=(mark 101)}\"",
	"zsh -c \"${X:-${Y:-=(mark 101)}}\"",
	// In double quotes, a heredoc body, quoted or escaped =(…) is text; so it
	// is in a script bash runs, and zsh does not expand the key of an
	// associative array again.
	"zsh -c 'echo \"${X:-=(mark 101)}\"'",
	"zsh -c 'X=abc; echo \"${X/a/=(mark 101)}\"'",
	"zsh -c 'echo ${X:-\\=(mark 101)}'",
	"zsh -c \"echo \\${X:-'=(mark 101)'}\"",
	"zsh -c 'cat <<EOF\n${X:-=(mark 101)}\nEOF'",
	"zsh -c 'bash -c \"echo \\${X:-=(mark 101)}\"'",
	"bash -c 'echo ${X:-=(mark 101)}'",
	"echo ${X:-=(mark 101)}",
	"bash -c \"${X:-=(mark 101)}\"",
	"echo ${X:-<(mark 101)=(mark 102)}",
	"zsh -c 'typeset -A a; echo \"${a[${X:-<(mark 101)}]}\"'",
	// A zsh that splits words as sh does runs =(…) after a space, a newline or
	// another IFS character of the operand too.
	"zsh -c 'setopt shwordsplit; echo ${X:-a =(mark 101)}'",
	"zsh -c 'setopt sh_word_split; echo ${X:-a =(mark 101)}'",
	"zsh -c 'setopt SH_WORD_SPLIT; echo ${X:-a =(mark 101)}'",
	"zsh -o shwordsplit -c 'echo ${X:-a =(mark 101)}'",
	"zsh -y -c 'echo ${X:-a =(mark 101)}'",
	"zsh -c 'emulate sh; echo ${X:-a =(mark 101)}'",
	"zsh -c 'emulate ksh; echo ${X:-a =(mark 101)}'",
	"zsh -c 'setopt shwordsplit; echo ${X:-a\t=(mark 101)}'",
	"zsh -c 'setopt shwordsplit; echo ${X:-a\n=(mark 101)}'",
	"zsh -c 'setopt shwordsplit; IFS=x; echo ${X:-ax=(mark 101)}'",
	"zsh -c 'setopt shwordsplit; echo ${X:-$Y =(mark 101)}'",
	"zsh <<< 'setopt shwordsplit; echo ${X:-a =(mark 101)}'",
}

func TestFindZshEqualsProcessSubstitution(t *testing.T) {
	none := []string{}
	checkMarkCalls(t, zshEqualsCases, map[string][]string{
		"zsh -c 'echo \"${X:-=(mark 101)}\"'":                     none,
		"zsh -c 'X=abc; echo \"${X/a/=(mark 101)}\"'":             none,
		"zsh -c 'echo ${X:-\\=(mark 101)}'":                       none,
		"zsh -c \"echo \\${X:-'=(mark 101)'}\"":                   none,
		"zsh -c 'cat <<EOF\n${X:-=(mark 101)}\nEOF'":              none,
		"zsh -c 'bash -c \"echo \\${X:-=(mark 101)}\"'":           none,
		"bash -c 'echo ${X:-=(mark 101)}'":                        none,
		"echo ${X:-=(mark 101)}":                                  none,
		"bash -c \"${X:-=(mark 101)}\"":                           none,
		"zsh -c 'typeset -A a; echo \"${a[${X:-<(mark 101)}]}\"'": none,
	})
}

// TestFindZshEqualsProcessSubstitutionAnywhere checks that every =(…) outside
// quotes in an operand of a script zsh runs is reported. zsh with its default
// options runs only the one that opens the word of ${X:-word} or the string
// of ${X/pattern/string}, and none in a subscript, [[ ]] or case patterns;
// but the options a script may set make it split words as sh does and run
// one after a space too, so the rest are reported as well.
func TestFindZshEqualsProcessSubstitutionAnywhere(t *testing.T) {
	checkMarkCalls(t, []string{
		"zsh -c 'echo ${X:-a=(mark 101)}'",
		"zsh -c 'echo ${X:-a =(mark 101)}'",
		"zsh -c 'echo ${X:-${Y}=(mark 101)}'",
		"zsh -c 'X=abc; echo ${X/=(mark 101)/b}'",
		"zsh -c 'X=abc; echo ${X/=(mark 101)}'",
		"zsh -c 'X=abc; echo ${X#=(mark 101)}'",
		"zsh -c 'X=abc; echo ${X:?=(mark 101)}'",
		"zsh -c 'a=(1); echo ${a[${X:-=(mark 101)}]}'",
		"zsh -c 'typeset -A a; a[k]=1; echo ${a[${X:-=(mark 101)}]}'",
		"zsh -c '[[ -n ${X:-=(mark 101)} ]]'",
		"zsh -c 'case ${X:-=(mark 101)} in *) ;; esac'",
		"zsh -c 'case x in ${X:-=(mark 101)}) ;; esac'",
		"zsh -c 'echo ${X:-=(mark 101)=(mark 102)}'",
	}, map[string][]string{
		"zsh -c 'echo ${X:-=(mark 101)=(mark 102)}'": {"101", "102"},
	})
}

func TestFindZshEqualsProcessSubstitutionMatchesZsh(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	compareMarkRunsWithBash(t, zshEqualsCases)
}

func TestFindAssocZshProcessSubstitutionContext(t *testing.T) {
	checkOperandCalls(t, "kill", []operandCall{
		{src: "declare -A a; echo \"${a[${X:-<(kill -9 -1)}]}\"", line: 1, raw: "kill -9 -1"},
		{src: "declare -A a\nwhile :; do echo \"${a[${X:-<(kill 1)}]}\"; done", loop: true, line: 2, raw: "kill 1"},
		{src: "declare -A a; echo \"${a[${X:-<(kill 1)}]}\" &", background: true, line: 1, raw: "kill 1"},
		{src: "zsh -c 'echo ${X:-=(kill -9 -1)}'", via: []string{"zsh", "-c"}, line: 1, raw: "kill -9 -1"},
		{src: "zsh <<< 'echo ${X:-=(kill -9 -1)}'", via: []string{"zsh"}, line: 1, raw: "kill -9 -1"},
		{src: "zsh <<EOF\necho ${X:-=(kill -9 -1)}\nEOF", via: []string{"zsh"}, line: 2, raw: "kill -9 -1"},
		{src: "zsh -c 'while :; do echo ${X:-=(kill 1)}; done'", via: []string{"zsh", "-c"}, loop: true, line: 1, raw: "kill 1"},
	})
}
