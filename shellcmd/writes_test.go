package shellcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The programs run the cases too, when the machine has them. In a case # stands
// for a program that changes every line and f, g for the files.
func TestInPlaceFiles(t *testing.T) {
	programs := map[string]string{"sed": "s/a/Z/", "perl": "s/a/Z/", "ruby": `$_.sub!(/a/,"Z")`}
	for _, tc := range []struct {
		command string
		inPlace bool
		files   string
	}{
		{"sed -i # f g", true, "f g"},
		{"sed -Ei # f", true, "f"},
		{"sed -ni # f", true, "f"},
		{"sed -Ei.bak # f", true, "f"},
		{"sed --in # f", true, "f"},
		{"sed --in-place=.bak # f", true, "f"},
		{"sed # f -i", true, "f"},
		{"sed -i -e # f g", true, "f g"},
		{"sed -ie # f", true, "f"},
		{"sed -e# -i f", true, "f"},
		{"sed -i --exp # f g", true, "f g"},
		{"sed -i --expression=# f g", true, "f g"},
		{"sed -l 5 -i # f", true, "f"},
		{"sed --line-length 5 -i # f", true, "f"},
		{"sed -i -- # f g", true, "f g"},
		{"sed -- # f -i", false, ""},
		{"sed -es/i/x/ f", false, ""},
		{"sed -l5i # f", false, ""},
		{"sed # f", false, ""},
		{"sed --quiet # f", false, ""},
		{"perl -pi -e # f g", true, "f g"},
		{"perl -pi.bak -e # f", true, "f"},
		{"perl -i.bak -pe # f", true, "f"},
		{"perl -0777pi -e # f", true, "f"},
		{"perl -F: -pi -e # f", true, "f"},
		{"perl -I lib -pi -e # f", true, "f"},
		{"perl -pi -e # -- f", true, "f"},
		{"perl -pi p.pl f g", true, "f g"},
		{"perl -Ei # f", false, ""},
		{"perl -Mi -pe # f", false, ""},
		{"perl -CSDi -pe # f", false, ""},
		{"perl -d:i -pe # f", false, ""},
		{"perl -pe # f -i", false, ""},
		{"ruby -pi -e # f", true, "f"},
		{"ruby -W0pi -e # f", true, "f"},
		{"ruby -r set -pi -e # f", true, "f"},
		{"ruby --encoding utf-8 -pi -e # f", true, "f"},
		{"ruby --encoding=utf-8 -pi -e # f", true, "f"},
		{"ruby -i --crash-report t -pe # f", true, "f"},
		{"ruby -ri -pe # f", false, ""},
		{"ruby -Fi -pe # f", false, ""},
		{"tee -i f", false, ""},
	} {
		t.Run(tc.command, func(t *testing.T) {
			words := strings.Fields(tc.command)
			name, args := words[0], words[1:]
			for i := range args {
				args[i] = strings.Replace(args[i], "#", programs[name], 1)
			}
			indexes, inPlace := InPlaceFiles(name, args)
			var files []string
			for _, i := range indexes {
				files = append(files, args[i])
			}
			if inPlace != tc.inPlace || strings.Join(files, " ") != tc.files {
				t.Fatalf("InPlaceFiles = %q, %v, want %q, %v", files, inPlace, tc.files, tc.inPlace)
			}
			if _, err := exec.LookPath(name); err != nil || programs[name] == "" {
				return
			}
			dir := t.TempDir()
			for file, body := range map[string]string{"f": "a\n", "g": "a\n", "p.pl": programs["perl"]} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := testShellCommand(t, nil, dir, nil, name, args...)
			cmd.Dir = dir
			// Some of the cases that edit nothing are errors of the program.
			if out, err := cmd.CombinedOutput(); err != nil && tc.inPlace {
				t.Fatalf("%v: %s", err, out)
			}
			var changed []string
			for _, file := range []string{"f", "g"} {
				if body, err := os.ReadFile(filepath.Join(dir, file)); err != nil {
					t.Fatal(err)
				} else if string(body) != "a\n" {
					changed = append(changed, file)
				}
			}
			if strings.Join(changed, " ") != tc.files {
				t.Fatalf("%s changed %q, want %q", name, changed, tc.files)
			}
		})
	}
}

func TestCallWrites(t *testing.T) {
	for src, want := range map[string][]FileWrite{
		`x > a >> b >| c &> d &>> e`:     {{Path: "a"}, {Path: "b"}, {Path: "c"}, {Path: "d"}, {Path: "e"}},
		`x 2> err >& all 1>& one`:        {{Path: "err"}, {Path: "all"}, {Path: "one"}},
		`x 2>&1 >&2 >&- >&3- < in <> rw`: nil,
		`x 2>&$fd <<< text`:              nil,
		`sed -Ei s/a/b/ ~/f "$g" > log`:  {{Path: "log"}, {Path: "~/f", Tilde: TildeHome}, {Path: `"$g"`}},
		`sed -n p f`:                     nil,
	} {
		calls, err := Calls(src)
		if err != nil {
			t.Fatal(err)
		}
		if got := calls[0].Writes(); !reflect.DeepEqual(got, want) {
			t.Errorf("Writes of %s = %+v, want %+v", src, got, want)
		}
	}
}
