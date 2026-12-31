package shellcmd

import (
	"fmt"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// ownNameText is what a text given to eval or trap names the script by; $0_x is $0 before a text.
var ownNameText = regexp.MustCompile(`\$0|\$\{[#!]?0+\b|BASH_SOURCE|BASH_ARGV0`)

// NeedsOwnName tells whether a shell script asks for its own name or place ($0, BASH_SOURCE, BASH_ARGV0): run from
// another place or given as a text, it would get another answer. A script that does not parse is an error, not an answer.
func NeedsOwnName(script string) (bool, error) {
	tree, full, err := parseShell(script)
	if err != nil {
		return false, fmt.Errorf("shellcmd: parse script: %w", err)
	}
	needs := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.ParamExp:
			needs = needs || node.Param != nil && ownNameParam(node.Param.Value)
		case *syntax.CallExpr:
			if len(node.Args) == 0 {
				break
			}
			if name, _ := syntaxCallName(node.Args); name != "eval" && name != "trap" {
				break
			}
			start, end := node.Pos().Offset(), node.End().Offset()
			if end <= uint(len(full)) && start < end {
				needs = needs || ownNameText.MatchString(full[start:end])
			}
		}
		return !needs
	})
	return needs, nil
}

// ownNameParam tells whether ${name} is the name or the place of the script; ${00} is $0 too.
func ownNameParam(name string) bool {
	return name == "BASH_SOURCE" || name == "BASH_ARGV0" || name != "" && strings.Trim(name, "0") == ""
}
