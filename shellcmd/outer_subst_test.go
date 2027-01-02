package shellcmd

import (
	"fmt"
	"strings"
	"testing"
)

// The shell that reads a command runs the substitutions in its double quotes before the script they stand in starts.
func TestSubstitutionBelongsToTheShellThatRunsIt(t *testing.T) {
	for cmd, want := range map[string]string{
		`ssh h "echo $(date)"`:                       `ssh|ssh>echo|>date`,
		`bash -c "echo $(date)"`:                     `bash|bash -c>echo|>date`,
		"bash -c \"echo `date`\"":                    `bash|bash -c>echo|>date`,
		`graft exec -- bash -c "$(cat x.sh)"`:        `graft|graft exec>bash|>cat`,
		`timeout 5 bash -c "echo ${X:-$(date)}"`:     `timeout|timeout>bash|timeout bash -c>echo|>date`,
		`bash -c "echo $(( $(date) + 1 ))"`:          `bash|bash -c>echo|>date`,
		`ssh h echo "a $(date)" "b $(id)"`:           `ssh|ssh>echo|>date|>id`,
		`xargs bash -c "echo $(sh -c "id $(date)")"`: `xargs|xargs>bash|xargs bash -c>echo|>sh|sh -c>id|>date`,
		// Two shells down the text is the same one.
		`ssh h "bash -c 'echo $(date)'"`:       `ssh|ssh>bash|ssh bash -c>echo|>date`,
		`bash -c "ssh h 'eval \"x $(date)\"'"`: `bash|bash -c>ssh|bash -c ssh>eval|bash -c ssh eval>x|>date`,
		// A shell in a substitution may read its script from its input.
		`bash -c "echo $(bash <<< 'id')"`:           `bash|bash -c>echo|>bash|bash>id`,
		"ssh h \"echo $(bash <<'EOF'\nid\nEOF\n)\"": `ssh|ssh>echo|>bash|bash>id`,
		`eval "echo $(echo 'id' | bash)"`:           `eval|eval>echo|>echo|>bash|pipe bash>id`,
		`ssh h "bash -c 'echo $(bash <<< id)'"`:     `ssh|ssh>bash|ssh bash -c>echo|>bash|bash>id`,
		`time eval "time -x echo $(kill 2)"`:        `time|time>eval|time eval>time|time eval time>-x|time>kill`,
		// These the nested shell runs.
		`ssh h 'bash -c "echo $(date)"'`: `ssh|ssh>bash|ssh bash -c>echo|ssh>date`,
		`bash -c "echo \$(date) $(id)"`:  `bash|bash -c>echo|bash -c>date|>id`,
		`bash -c 'echo $(bash <<< id)'`:  `bash|bash -c>echo|bash -c>bash|bash -c bash>id`,
		`ssh h 'echo $(date)'`:           `ssh|ssh>echo|ssh>date`,
	} {
		calls, err := Calls(cmd)
		if err != nil {
			t.Errorf("%s: %v", cmd, err)
		}
		left := strings.Split(want, "|")
		var extra []string
		for _, call := range calls {
			got := strings.TrimPrefix(fmt.Sprintf("%s>%s", strings.Join(call.Via, " "), call.Name), ">")
			found := false
			for i, entry := range left {
				if strings.TrimPrefix(entry, ">") == got {
					left, found = append(left[:i:i], left[i+1:]...), true
					break
				}
			}
			if !found {
				extra = append(extra, got)
			}
		}
		if len(left)+len(extra) > 0 {
			t.Errorf("%s:\n missing %q\n   extra %q", cmd, left, extra)
		}
	}
}
