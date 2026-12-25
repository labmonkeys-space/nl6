//go:build unix

/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// killGrace is how long a stopped command's group gets between SIGTERM and
// SIGKILL. A variable so a test can shorten it.
var killGrace = 5 * time.Second

const (
	// maxPartialLine is how much output without a newline is held before it
	// is written as a line of its own.
	maxPartialLine = 64 << 10
	// groupPoll is how often the runner checks whether a group is gone.
	groupPoll = 20 * time.Millisecond
	// outputGrace is how long the runner keeps reading output after the shell
	// exits, for a background child that still holds stdout.
	outputGrace = 2 * time.Second
	// killWait is how long the runner waits for a group after SIGKILL before
	// it gives up on it.
	killWait = 2 * time.Second
)

// runCommand runs command with sh -c in dir, in a process group of its own,
// and copies its stdout and stderr to out with every line prefixed "  | ".
// When timeout passes or ctx ends, the whole group gets SIGTERM and, after
// killGrace, SIGKILL; runCommand returns once no process of the group is
// left, or killWait after the SIGKILL, saying so on out. A non-zero exit is
// an error that carries the code. A command that exits, with any code, may
// leave background processes running, for example a collector it
// started; runCommand says so on out and leaves them. It stops reading their
// output outputGrace after the shell exits, so one that still writes to the
// stdout or stderr it inherited gets SIGPIPE.
func runCommand(ctx context.Context, dir, command string, timeout time.Duration, out io.Writer) error {
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	w := &linePrefixer{w: out, prefix: "  | "}
	defer w.flush()
	// One writer for both streams, so exec writes to it from one goroutine.
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = outputGrace
	if err := cmd.Start(); err != nil {
		return err
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var stopped error
	select {
	case err := <-done:
		if groupAlive(pgid) {
			w.flush()
			_, _ = fmt.Fprintf(out, "the command left processes running in process group %d\n", pgid)
		}
		return exitError(err)
	case <-timer.C:
		stopped = fmt.Errorf("timed out after %s", timeout)
	case <-ctx.Done():
		stopped = ctx.Err()
	}
	// The group, not the shell: cmd.Wait returns when the shell is gone,
	// while a background child that ignores SIGTERM lives on.
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	kill := time.Now().Add(killGrace)
	giveUp := kill.Add(killWait)
	killed, stuck := false, false
	for groupAlive(pgid) {
		now := time.Now()
		if !killed && now.After(kill) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			killed = true
		}
		// A process in uninterruptible sleep outlives SIGKILL.
		if stuck = now.After(giveUp); stuck {
			break
		}
		time.Sleep(groupPoll)
	}
	<-done
	if stuck {
		w.flush()
		_, _ = fmt.Fprintf(out, "process group %d still has processes\n", pgid)
	}
	return stopped
}

// groupAlive reports whether any process of the group is left. The shell
// counts until cmd.Wait has reaped it. A variable so a test can fake a
// process that survives SIGKILL.
var groupAlive = func(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }

// exitError turns the result of cmd.Wait into the runner's error.
func exitError(err error) error {
	var ee *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		// ErrWaitDelay: the shell exited 0 and a background child kept
		// stdout open; the command itself succeeded.
		return nil
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		return fmt.Errorf("command exited with code %d", ee.ExitCode())
	default:
		return fmt.Errorf("command failed: %w", err)
	}
}

// linePrefixer writes each complete line to w with prefix in front.
type linePrefixer struct {
	w       io.Writer
	prefix  string
	partial []byte // the start of a line whose newline has not come yet
}

func (p *linePrefixer) Write(b []byte) (int, error) {
	p.partial = append(p.partial, b...)
	for {
		i := bytes.IndexByte(p.partial, '\n')
		if i < 0 {
			break
		}
		_, _ = fmt.Fprintf(p.w, "%s%s\n", p.prefix, p.partial[:i])
		p.partial = p.partial[i+1:]
	}
	// Output that never ends a line must not grow without bound.
	if len(p.partial) >= maxPartialLine {
		p.flush()
	}
	return len(b), nil
}

// flush writes the held output, which has no newline yet, as a line.
func (p *linePrefixer) flush() {
	if len(p.partial) > 0 {
		_, _ = fmt.Fprintf(p.w, "%s%s\n", p.prefix, p.partial)
		p.partial = nil
	}
}
