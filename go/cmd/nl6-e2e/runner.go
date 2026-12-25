/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// runOptions are the command line switches of one run.
type runOptions struct {
	Reuse bool // run on a fleet that already holds devices, and leave them
	Keep  bool // leave the devices this run created
}

// runResult is what one run recorded.
type runResult struct {
	Version            string // of the nl6 the run drove
	StartedAt, EndedAt time.Time
	Rows               []Row // every journal row of the run, oldest first
	Snapshot           json.RawMessage
	Scenarios          []json.RawMessage
}

// createRetryBudget bounds how long one device POST keeps retrying while
// nl6 creates another batch.
const createRetryBudget = 5 * time.Minute

// Variables so a test can shorten them.
var (
	// cleanupBudget bounds the cleanup up to the device deletes: the journal
	// stop, the scenario stop, the wait for a device batch and the fleet
	// list. It runs on a fresh context because the run's context is already
	// cancelled after an interrupt.
	cleanupBudget = 60 * time.Second
	// pollInterval is how often the runner reads a scenario's phase or the
	// state of a device batch.
	pollInterval = time.Second
)

// execute runs a test file against the nl6 behind c and returns what the
// journal recorded. It checks that nl6 runs the way the file requires before
// it changes anything, opens the journal before any device exists, runs the
// before_fleet commands, creates the fleet, walks the steps and reads the
// rows. Whatever happens after the journal opens, it stops the journal and
// deletes the devices the run created, unless opts.Keep. It writes progress
// to log.
//
// A failed step's error names it as "step N (kind)", counting from 1, and a
// failed before_fleet command as "before_fleet N (run)". The run
// fails when a step fails, when the journal lost rows and when cleanup fails;
// it never judges what the fleet sent.
func execute(ctx context.Context, c *Client, tf *TestFile, opts runOptions, log io.Writer) (res *runResult, err error) {
	r := &runner{c: c, tf: tf, log: log, res: &runResult{StartedAt: time.Now()}}
	before, err := r.preflight(ctx, opts.Reuse)
	if err != nil {
		return nil, err
	}
	if r.journal, err = openJournal(ctx, c); err != nil {
		return nil, err
	}
	defer func() {
		if cerr := r.cleanup(before, opts.Keep); cerr != nil {
			res, err = nil, errors.Join(err, fmt.Errorf("cleanup: %w", cerr))
		}
	}()
	for i, cmd := range tf.BeforeFleet {
		if err := r.timed(fmt.Sprintf("before_fleet %d (run)", i+1), func() error { return r.step(ctx, Step{Run: &cmd}) }); err != nil {
			return nil, err
		}
	}
	if err := r.createFleet(ctx); err != nil {
		return nil, err
	}
	for i, s := range tf.Steps {
		name := fmt.Sprintf("step %d (%s)", i+1, strings.Join(s.setKinds(), ","))
		if err := r.timed(name, func() error { return r.step(ctx, s) }); err != nil {
			return nil, err
		}
	}
	if r.res.Snapshot, err = c.Snapshot(ctx); err != nil {
		return nil, err
	}
	if r.res.Rows, err = r.journal.All(ctx); err != nil {
		return nil, err
	}
	r.res.EndedAt = time.Now()
	return r.res, nil
}

// timed runs one named part of the run, logs its start, its end and how long
// it took, and puts the name in front of its error.
func (r *runner) timed(name string, part func() error) error {
	_, _ = fmt.Fprintf(r.log, "%s: start\n", name)
	start := time.Now()
	err := part()
	took := time.Since(start).Round(time.Millisecond)
	if err != nil {
		_, _ = fmt.Fprintf(r.log, "%s: failed after %s\n", name, took)
		return fmt.Errorf("%s: %w", name, err)
	}
	_, _ = fmt.Fprintf(r.log, "%s: done in %s\n", name, took)
	return nil
}

// runner is the state of one execute call.
type runner struct {
	c       *Client
	tf      *TestFile
	log     io.Writer
	journal *journalView
	res     *runResult
	// scenarioID is the scenario this run submitted and has not finished with:
	// set at submit, cleared once its report is attached. Cleanup ends it.
	scenarioID string
}

// preflight checks, without changing anything, that nl6 runs the way the test
// file requires and holds no devices unless reuse. It returns the IPs of the
// fleet as it found it, so cleanup deletes only what the run added. A device
// batch that nl6 is still creating, such as the auto-start one, is waited for
// first, within createRetryBudget: its devices are not the run's.
func (r *runner) preflight(ctx context.Context, reuse bool) (map[string]bool, error) {
	var err error
	if r.res.Version, err = r.c.Version(ctx); err != nil {
		return nil, fmt.Errorf("cannot reach nl6 at %s (--nl6): %w", r.c.baseURL, err)
	}
	want, err := r.tf.RequiredFlags()
	if err != nil {
		return nil, err
	}
	have, err := r.c.Flags(ctx)
	if err != nil {
		return nil, err
	}
	var wrong []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		got, reported := have[name]
		switch w := want[name]; {
		case !reported:
			wrong = append(wrong, fmt.Sprintf("nl6 does not report -%s: it is unknown or carries a credential, so a test file cannot require it", name))
		case w == "" && got == "":
			wrong = append(wrong, fmt.Sprintf("-%s: nl6 has it unset, the test file requires it set", name))
		case w != "" && !sameFlagValue(got, w):
			wrong = append(wrong, fmt.Sprintf("-%s: nl6 has %q, the test file requires %q", name, got, w))
		}
	}
	if len(wrong) > 0 {
		return nil, fmt.Errorf("nl6 was not started the way the test file requires:\n  %s", strings.Join(wrong, "\n  "))
	}
	silent, err := r.c.Fidelity(ctx)
	if err != nil {
		return nil, err
	}
	if silent && !sameFlagValue("true", want["fidelity"]) {
		return nil, errors.New("the fleet is silent (-fidelity or POST /api/v1/fidelity): interface changes send nothing")
	}
	waitCtx, cancel := context.WithTimeout(ctx, createRetryBudget)
	defer cancel()
	if err := r.waitForBatch(waitCtx); err != nil {
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, errBatchRunning):
			return nil, fmt.Errorf("%w after %s: run again when it is done", err, createRetryBudget)
		}
		return nil, err
	}
	devices, err := r.c.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	if len(devices) > 0 && !reuse {
		return nil, fmt.Errorf("the fleet already holds %d devices: delete them, or pass --reuse to run next to them", len(devices))
	}
	before := map[string]bool{}
	for _, d := range devices {
		before[d.IP] = true
	}
	return before, nil
}

// sameFlagValue reports whether the value nl6 reports for a flag, got, is
// the value the test file requires, want. nl6 reports a duration and a
// boolean in its own form, 1m0s for 1m and true for 1, so those compare by
// value and everything else as a string. A bare number required of a
// duration is seconds, the other form the -flow-* interval flags take.
func sameFlagValue(got, want string) bool {
	if got == want {
		return true
	}
	if g, err := time.ParseDuration(got); err == nil {
		if secs, err := strconv.Atoi(want); err == nil {
			return g.Seconds() == float64(secs)
		}
		w, err := time.ParseDuration(want)
		return err == nil && g == w
	}
	if g, err := strconv.ParseBool(got); err == nil {
		w, err := strconv.ParseBool(want)
		return err == nil && g == w
	}
	return false
}

// createFleet posts each device block in file order, then the links. A POST
// that collides with another batch in progress waits as nl6 asks and tries
// again, within createRetryBudget for the whole fleet.
func (r *runner) createFleet(ctx context.Context) error {
	deadline := time.Now().Add(createRetryBudget)
	for i, body := range r.tf.Fleet.Devices {
		for {
			err := r.c.CreateDevices(ctx, body)
			if err == nil {
				break
			}
			wait, busy := retryAfter(err)
			if !busy || time.Now().Add(wait).After(deadline) {
				return fmt.Errorf("fleet.devices[%d]: %w", i, err)
			}
			_, _ = fmt.Fprintf(r.log, "fleet.devices[%d]: nl6 is creating another batch, retrying in %s\n", i, wait)
			if err := sleep(ctx, wait); err != nil {
				return fmt.Errorf("fleet.devices[%d]: %w", i, err)
			}
		}
	}
	if len(r.tf.Fleet.Links) > 0 {
		if err := r.c.AddLinks(ctx, r.tf.Fleet.Links); err != nil {
			return fmt.Errorf("fleet.links: %w", err)
		}
	}
	return nil
}

// step runs one step. An action step first marks the journal, so the waits
// after it count only rows recorded from the action on.
func (r *runner) step(ctx context.Context, s Step) error {
	act := func(post func() error) error {
		if err := r.journal.Mark(ctx); err != nil {
			return err
		}
		return post()
	}
	switch {
	case s.Run != nil:
		return runCommand(ctx, r.tf.dir, s.Run.Command, time.Duration(s.Run.Timeout), r.log)
	case s.Wait != nil:
		var exporters []string
		if s.Wait.Sent.EachDevice {
			devices, err := r.c.ListDevices(ctx)
			if err != nil {
				return err
			}
			for _, d := range devices {
				if d.Exports(s.Wait.Sent.Protocol) {
					exporters = append(exporters, d.IP)
				}
			}
		}
		return r.journal.Wait(ctx, s.Wait.Sent, exporters, time.Duration(s.Wait.Timeout))
	case s.Interface != nil:
		i := s.Interface
		return act(func() error {
			if i.Oper != "" {
				if err := r.c.SetOperStatus(ctx, i.Device, i.IfIndex, i.Oper, time.Duration(i.Duration)); err != nil {
					return err
				}
			}
			if i.Admin != "" {
				return r.c.SetAdminStatus(ctx, i.Device, i.IfIndex, i.Admin, time.Duration(i.Duration))
			}
			return nil
		})
	case s.Trap != nil:
		return act(func() error { return r.c.FireTrap(ctx, s.Trap.Device, s.Trap.Name, s.Trap.Overrides) })
	case s.Syslog != nil:
		return act(func() error { return r.c.FireSyslog(ctx, s.Syslog.Device, s.Syslog.Name, s.Syslog.Overrides) })
	case s.YangPushReset != nil:
		return act(func() error {
			reset, deferred, err := r.c.YangPushReset(ctx, s.YangPushReset.Collector)
			if err == nil {
				_, _ = fmt.Fprintf(r.log, "yangpush-reset: %d devices reset, %d deferred\n", reset, deferred)
			}
			return err
		})
	case s.Scenario != nil:
		return act(func() error { return r.runScenario(ctx, s.Scenario) })
	case s.Settle != nil:
		return sleep(ctx, time.Duration(*s.Settle))
	}
	return errors.New("the step has no kind")
}

// cleanup stops the journal and, unless keep, waits until nl6 creates no
// device batch and deletes every device that is in the fleet now and was not
// before the run. It runs on its own context so an interrupted run still
// cleans up. Everything before the deletes shares cleanupBudget. The deletes
// take as long as the fleet is large, each within the request timeout, and
// end at the first one nl6 does not answer in that time. Every other failure
// is reported, and none stops it.
func (r *runner) cleanup(before map[string]bool, keep bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupBudget)
	defer cancel()
	var errs []error
	if err := r.journal.Close(ctx); err != nil {
		errs = append(errs, err)
	}
	// A running scenario freezes fleet membership, so it goes first, even
	// under keep: the devices a run leaves must stay deletable.
	if err := r.dropScenario(ctx); err != nil {
		errs = append(errs, err)
	}
	if keep {
		_, _ = fmt.Fprintln(r.log, "cleanup: --keep: leaving the devices this run created")
		return errors.Join(errs...)
	}
	// A batch the run abandoned, by an interrupt during creation, still adds
	// its devices, so the fleet is listed only once nl6 is done creating.
	if err := r.waitForBatch(ctx); errors.Is(err, errBatchRunning) {
		return errors.Join(append(errs, fmt.Errorf("%w: devices of this run will remain", err))...)
	} else if err != nil {
		return errors.Join(append(errs, fmt.Errorf("%w: the devices of this run may still exist", err))...)
	}
	devices, err := r.c.ListDevices(ctx)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("%w: the devices of this run may still exist", err))...)
	}
	var own []Device
	for _, d := range devices {
		if !before[d.IP] {
			own = append(own, d)
		}
	}
	deleted := 0
	for i, d := range own {
		// Not on ctx: a budget for the whole loop is a limit on the fleet
		// size. A second signal ends the process when this takes too long.
		err := r.c.DeleteDevice(context.Background(), d.ID)
		if errors.Is(err, context.DeadlineExceeded) {
			// Every further delete would wait as long, so the rest is
			// reported as one count.
			errs = append(errs, fmt.Errorf("nl6 did not answer a device delete within %s: %d devices of this run remain", requestTimeout, len(own)-i))
			break
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		deleted++
	}
	_, _ = fmt.Fprintf(r.log, "cleanup: deleted %d devices\n", deleted)
	return errors.Join(errs...)
}

// errBatchRunning is waitForBatch's error when ctx ends before the batch.
var errBatchRunning = errors.New("nl6 is still creating a device batch")

// waitForBatch returns once nl6 creates no device batch, and says on the log
// when it has to wait. It returns errBatchRunning when ctx ends first.
func (r *runner) waitForBatch(ctx context.Context) error {
	for busySeen := false; ; busySeen = true {
		busy, err := r.c.CreateBatchInProgress(ctx)
		switch {
		case err != nil && busySeen && ctx.Err() != nil:
			return errBatchRunning
		case err != nil:
			return err
		case !busy:
			return nil
		}
		if !busySeen {
			_, _ = fmt.Fprintln(r.log, "nl6 is creating a device batch, waiting for it before the fleet is read")
		}
		if sleep(ctx, pollInterval) != nil {
			return errBatchRunning
		}
	}
}

// runScenario submits the scenario, arms and starts it, waits until it ends
// and attaches its report. spec is the step's map: every key but the
// runner's own timeout goes to nl6 unchanged. The timeout covers the time from
// start until a terminal phase. A scenario that did not end well stays
// registered in r.scenarioID so cleanup ends it.
func (r *runner) runScenario(ctx context.Context, spec map[string]any) error {
	body, timeout, err := splitScenario(spec)
	if err != nil {
		return err
	}
	id, err := r.c.SubmitScenario(ctx, body)
	if err != nil {
		return err
	}
	r.scenarioID = id
	armed, excluded, err := r.c.ArmScenario(ctx, id)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(r.log, "scenario %s: armed %d participants, %d excluded\n", id, armed, excluded)
	if err := r.c.StartScenario(ctx, id); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(r.log, "scenario %s: running\n", id)
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	phase := "running" // the last phase read, for the timeout message
	// timedOut tells the timeout from an interrupt of the whole run.
	timedOut := func(err error) error {
		if ctx.Err() == nil && waitCtx.Err() != nil {
			return fmt.Errorf("scenario %s: still %s %s after start", id, phase, timeout)
		}
		return err
	}
	for {
		p, err := r.c.ScenarioStatus(waitCtx, id)
		if err != nil {
			return timedOut(err)
		}
		switch phase = p; phase {
		case "stopped":
			report, err := r.c.ScenarioReport(ctx, id)
			if err != nil {
				return err
			}
			r.res.Scenarios = append(r.res.Scenarios, report)
			r.scenarioID = ""
			return nil
		case "aborted", "canceled":
			// nl6 names no reason in the status or the report, only the phase.
			return fmt.Errorf("scenario %s ended %s", id, phase)
		}
		if err := sleep(waitCtx, pollInterval); err != nil {
			return timedOut(err)
		}
	}
}

// dropScenario ends the scenario this run has not finished with, so it does
// not keep the fleet frozen. It stops a running scenario and deletes one that
// never started. A scenario that has ended, by itself or by the stop, stays in
// nl6 with its report, and the log says where to read it; it no longer
// freezes the fleet. When the phase cannot be read it tries the stop and the
// delete both. It does nothing when the run has no unfinished scenario.
func (r *runner) dropScenario(ctx context.Context) error {
	id := r.scenarioID
	if id == "" {
		return nil
	}
	ended := func(phase string) {
		_, _ = fmt.Fprintf(r.log, "scenario %s ended %s; its report is at GET %s\n", id, phase, scenarioPath(id, "/report"))
	}
	phase, err := r.c.ScenarioStatus(ctx, id)
	switch {
	case err != nil:
		return errors.Join(err, r.c.StopScenario(ctx, id), r.c.DeleteScenario(ctx, id))
	case phase == "running":
		if err := r.c.StopScenario(ctx, id); err != nil {
			return err
		}
		ended("stopped")
		return nil
	case phase == "submitted" || phase == "armed":
		return r.c.DeleteScenario(ctx, id)
	}
	ended(phase)
	return nil
}

// sleep waits for d or until ctx ends, and then returns ctx's error.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
