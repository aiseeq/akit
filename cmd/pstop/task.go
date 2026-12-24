package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aiseeq/akit/v2/proc"
)

// agentTask is a shell call of Claude Code, told by the file the shell writes to: …/SESSION/tasks/ID.output.
type agentTask struct{ session, id string }

var errNoTask = errors.New("no background task")

// taskAdvice completes the refusal to stop a process: which background task it runs in and who
// stops that task. It is "" when the process runs in none. session is the caller's own, "" when unknown; ownUnit
// tells that --own-unit has just refused, so it is not the advice.
func taskAdvice(root string, pid int, session string, ownUnit bool) string {
	task, orphan, err := findTask(root, pid)
	switch {
	case errors.Is(err, errNoTask):
		return ""
	case err != nil:
		return fmt.Sprintf("whether it belongs to a background task is unknown: %v", err)
	case session == "":
		return fmt.Sprintf("it belongs to background task %s of session %s, which is the one to stop it", task.id, task.session)
	case task.session != session:
		return fmt.Sprintf("it belongs to background task %s of another session, %s: leave it to that session", task.id, task.session)
	case orphan && ownUnit:
		return ""
	case orphan:
		return fmt.Sprintf("it was started in task %s of this session and its parent has exited: if you started it and not another agent of the session, pstop --own-unit %d is the mode for it", task.id, pid)
	}
	if own, _, err := findTask(root, self); err == nil && own == task { // to stop the task is to stop this call
		if ownUnit && !isAncestor(root, pid) {
			return fmt.Sprintf("it runs in the same call: pstop %d, without --own-unit, is the mode for a process this call started", pid)
		}
		return ""
	}
	return fmt.Sprintf("it belongs to background task %s of this session: if you started it and not another agent of the session, the TaskStop tool with task_id %s stops it, the whole task and not this process alone; an agent without TaskStop gives the task_id to the agent that launched it", task.id, task.id)
}

// isAncestor reports whether pstop runs under pid.
func isAncestor(root string, pid int) bool {
	for p, depth := self, 0; p > 1 && depth < 64; depth++ {
		s, err := proc.ReadStat(root, p)
		if err != nil {
			return false
		}
		if p = s.Ppid; p == pid {
			return true
		}
	}
	return false
}

// findTask looks for the task in the process and in its ancestors below the service manager: a process with
// redirected output is told by the shell above it. orphan reports that nothing of the task is left above the process
// but a service manager, so there is no task to stop any more. Without a task the error is errNoTask, or why some
// process of the chain could not be asked.
func findTask(root string, pid int) (task agentTask, orphan bool, err error) {
	err = errNoTask
	top := false // the previous process of the walk belongs to the task
	for p, depth := pid, 0; depth < 64; depth++ {
		s, statErr := proc.ReadStat(root, p)
		if statErr != nil {
			if err != nil && !errors.Is(statErr, os.ErrNotExist) {
				err = statErr
			}
			return task, false, err
		}
		if p <= 1 || strings.EqualFold(s.Comm, "systemd") {
			return task, err == nil && top, err
		}
		t, taskErr := taskOutput(root, p)
		top = taskErr == nil && (err != nil || t == task)
		switch {
		case top:
			task, err = t, nil
		case errors.Is(err, errNoTask) && taskErr != nil && !errors.Is(taskErr, errNoTask):
			err = taskErr
		}
		p = s.Ppid
	}
	return task, false, err
}

// taskOutput tells the task by the file the process writes its output to.
func taskOutput(root string, pid int) (agentTask, error) {
	path, err := os.Readlink(filepath.Join(root, strconv.Itoa(pid), "fd", "1"))
	if errors.Is(err, os.ErrNotExist) {
		return agentTask{}, errNoTask // the output is closed or the process has ended
	}
	if err != nil {
		return agentTask{}, fmt.Errorf("output of PID %d: %w", pid, err)
	}
	dir, name := filepath.Split(strings.TrimSuffix(path, " (deleted)"))
	id, ok := strings.CutSuffix(name, ".output")
	dir = filepath.Clean(dir)
	if !ok || id == "" || filepath.Base(dir) != "tasks" {
		return agentTask{}, errNoTask
	}
	return agentTask{session: filepath.Base(filepath.Dir(dir)), id: id}, nil
}

// refusal adds the advice to the error of a process that pstop does not stop.
func refusal(root string, pid int, refused error) error {
	advice := taskAdvice(root, pid, os.Getenv("CLAUDE_CODE_SESSION_ID"), errors.Is(refused, proc.ErrOwnUnitIneligible))
	if advice == "" {
		return refused
	}
	return fmt.Errorf("%w; %s", refused, advice)
}
