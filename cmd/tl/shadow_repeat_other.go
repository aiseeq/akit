//go:build !linux

package main

import "os/exec"

// shadowRepeatStop is nil here: a stopped repeat is killed, the default of exec.CommandContext.
func shadowRepeatStop(*exec.Cmd) func() error { return nil }

// lowPriority runs exe as it is: the priority tools are those of Linux.
func lowPriority(exe string) (string, []string) { return exe, nil }
