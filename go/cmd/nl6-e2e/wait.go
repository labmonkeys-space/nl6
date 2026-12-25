/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

var (
	// errJournalRestarted means someone else cleared the journal during the
	// run, so the rows the runner counts are no longer its own.
	errJournalRestarted = errors.New("the journal was restarted during the run")
	// errJournalStopped means someone else stopped the journal during the
	// run, so the sends after that wrote no row.
	errJournalStopped = errors.New("the journal was stopped during the run: sends after that were not recorded")
	// errJournalDropped means the journal ring overwrote rows, so a count
	// could be short for a reason the test cannot see.
	errJournalDropped = errors.New("the journal dropped rows")
)

const defaultPollInterval = 250 * time.Millisecond

// journalView is the runner's read of one journal run. It owns the three
// integrity rules: the run was not restarted or stopped by someone else, and
// no row was dropped. Callers never see seqs, pages or the journal header.
//
// A wait counts the rows recorded after the mark. Only openJournal (the start
// of the run) and Mark move it, so several waits after one action all count
// from the same point.
type journalView struct {
	client   *Client
	startSeq uint64        // seq of the first row of this run
	mark     uint64        // waits count rows with a seq greater than this
	poll     time.Duration // pause between reads of a wait
}

// openJournal clears the journal, starts recording and returns a view whose
// first wait counts from the start of the run.
func openJournal(ctx context.Context, c *Client) (*journalView, error) {
	h, err := c.JournalStart(ctx)
	if err != nil {
		return nil, err
	}
	return &journalView{client: c, startSeq: h.StartSeq, mark: h.StartSeq - 1, poll: defaultPollInterval}, nil
}

// read returns the run's rows after since and applies the integrity rules.
// Every method reads through it.
func (j *journalView) read(ctx context.Context, since uint64) (JournalHeader, []Row, error) {
	h, rows, err := j.client.JournalSince(ctx, since)
	if err != nil {
		return h, nil, err
	}
	if h.StartSeq != j.startSeq {
		return h, nil, errJournalRestarted
	}
	// Only Close stops the journal, and nothing reads after it.
	if !h.Recording {
		return h, nil, errJournalStopped
	}
	if h.DroppedRows > 0 {
		return h, nil, fmt.Errorf("%w: %d rows were overwritten; the journal keeps %d rows and the run recorded more", errJournalDropped, h.DroppedRows, h.Capacity)
	}
	return h, rows, nil
}

// Mark sets the point later waits count from to "everything recorded so far".
// It stays there until the next Mark.
func (j *journalView) Mark(ctx context.Context) error {
	// Only the header is needed. nl6 answers no rows for a since past the
	// newest row, so a long run does not reread every row since the last mark.
	h, _, err := j.read(ctx, math.MaxUint64)
	if err != nil {
		return err
	}
	j.mark = h.NextSeq - 1
	return nil
}

// All returns every row of the run.
func (j *journalView) All(ctx context.Context) ([]Row, error) {
	_, rows, err := j.read(ctx, j.startSeq-1)
	return rows, err
}

// Close stops recording. The rows stay readable.
func (j *journalView) Close(ctx context.Context) error {
	_, err := j.client.JournalStop(ctx)
	return err
}

// Wait blocks until m is satisfied by rows after the mark. It does not move
// the mark, so a following Wait counts the same rows again. exporters is the
// device IPs that export m.Protocol, used only for each_device. It returns the
// context's error when ctx ends, and a message that shows the match and the
// end of the run when timeout passes.
func (j *journalView) Wait(ctx context.Context, m Match, exporters []string, timeout time.Duration) error {
	want := m.atLeast()
	if m.EachDevice && len(exporters) == 0 {
		return fmt.Errorf("wait for %s: no device exports %s", m, m.Protocol)
	}
	// Counts persist across polls, so each poll reads only rows it has not seen.
	counts := map[string]int{}
	cursor := j.mark
	deadline := time.Now().Add(timeout)
	for {
		_, rows, err := j.read(ctx, cursor)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if m.matches(r) {
				counts[r.Device]++
			}
			cursor = r.Seq
		}
		if short := shortfalls(m, exporters, counts, want); len(short) == 0 {
			return nil
		} else if !time.Now().Before(deadline) {
			return j.timeoutError(ctx, m, short, timeout)
		}
		pause := min(j.poll, time.Until(deadline))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// shortfall is one count that has not reached its target.
type shortfall struct {
	device    string // empty for a fleet-wide count
	saw, want int
}

// shortfalls returns what is still missing: one entry per silent exporter
// for each_device, otherwise one fleet-wide entry. Empty means satisfied.
func shortfalls(m Match, exporters []string, counts map[string]int, want int) []shortfall {
	var out []shortfall
	if m.EachDevice {
		for _, ip := range exporters {
			if counts[ip] < want {
				out = append(out, shortfall{ip, counts[ip], want})
			}
		}
		return out
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	if total < want {
		out = append(out, shortfall{"", total, want})
	}
	return out
}

func (j *journalView) timeoutError(ctx context.Context, m Match, short []shortfall, timeout time.Duration) error {
	var b strings.Builder
	fmt.Fprintf(&b, "timed out after %s waiting for %s", timeout, m)
	for _, s := range short {
		if s.device != "" {
			fmt.Fprintf(&b, "\n  device %s: saw %d of %d", s.device, s.saw, s.want)
		} else {
			fmt.Fprintf(&b, ": saw %d of %d", s.saw, s.want)
		}
	}
	rows, err := j.All(ctx)
	if err != nil {
		// Wrapped so errors.Is still sees an integrity failure.
		return fmt.Errorf("%s\nlast rows of the run: unavailable: %w", b.String(), err)
	}
	if len(rows) == 0 {
		b.WriteString("\nthe run has no rows")
		return errors.New(b.String())
	}
	rows = rows[max(len(rows)-5, 0):]
	fmt.Fprintf(&b, "\nlast %d rows of the run:", len(rows))
	for _, r := range rows {
		fmt.Fprintf(&b, "\n  seq=%d %s device=%s %s entry=%q kind=%q", r.Seq, r.Time, r.Device, r.Protocol, r.ID.Entry, r.ID.Kind)
		if id := r.ID.SubscriptionID; id != nil {
			fmt.Fprintf(&b, " subscription_id=%d", *id)
		}
		fmt.Fprintf(&b, " outcome=%s", r.Outcome)
	}
	return errors.New(b.String())
}

// matches reports whether r is a send m selects. A send-failed row counts
// only when m.Attempted is set.
func (m Match) matches(r Row) bool {
	switch {
	case r.Protocol != m.Protocol,
		m.Kind != "" && r.ID.Kind != m.Kind,
		m.Entry != "" && r.ID.Entry != m.Entry,
		m.SubscriptionID != nil && (r.ID.SubscriptionID == nil || *r.ID.SubscriptionID != *m.SubscriptionID),
		m.Device != "" && r.Device != m.Device:
		return false
	}
	return r.Outcome == "sent" || (m.Attempted && r.Outcome == "send-failed")
}

// atLeast is the number of matching rows the match asks for. A Match built by
// hand may leave Count at 0, which means 1.
func (m Match) atLeast() int { return max(m.Count, 1) }

// String describes the match the way a developer wrote it.
func (m Match) String() string {
	parts := []string{"protocol=" + m.Protocol}
	if m.Kind != "" {
		parts = append(parts, "kind="+m.Kind)
	}
	if m.Entry != "" {
		parts = append(parts, "entry="+m.Entry)
	}
	if m.SubscriptionID != nil {
		parts = append(parts, fmt.Sprintf("subscription_id=%d", *m.SubscriptionID))
	}
	if m.Device != "" {
		parts = append(parts, "device="+m.Device)
	}
	parts = append(parts, fmt.Sprintf("count>=%d", m.atLeast()))
	if m.EachDevice {
		parts = append(parts, "each_device")
	}
	if m.Attempted {
		parts = append(parts, "attempted")
	}
	return strings.Join(parts, " ")
}
