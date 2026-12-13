// SPDX-License-Identifier: AGPL-3.0-only

// Package schedule runs a collector on a timer (its -every flag), so a
// collector can run as a long-lived container beside the server instead of
// from cron. Stdlib only.
package schedule

import (
	"context"
	"log/slog"
	"time"
)

// Usage is the exit code a run returns for bad usage: it ends the loop,
// as running again would fail the same way.
const Usage = 2

// MinEvery is the shortest -every a collector accepts.
const MinEvery = time.Minute

// Loop calls run now and then once per every, timed from each run's start,
// until ctx ends (it then returns 0) or run returns Usage (Loop returns it).
// A run that fails (any other non-zero code) is tried again sooner: after
// a minute, then doubling, never later than every, so a server still
// starting or a short outage doesn't cost a whole interval.
func Loop(ctx context.Context, every time.Duration, log *slog.Logger, run func() int) int {
	return loop(ctx, every, time.Minute, log, run)
}

func loop(ctx context.Context, every, firstRetry time.Duration, log *slog.Logger, run func() int) int {
	retry := firstRetry
	for {
		start := time.Now()
		code := run()
		if code == Usage {
			return code
		}
		if ctx.Err() != nil {
			return 0
		}
		wait := every
		if code != 0 {
			wait = min(retry, every)
			retry = min(retry*2, every)
		} else {
			retry = firstRetry
		}
		next := start.Add(wait)
		if code == 0 && time.Until(next) <= 0 {
			// The run took longer than the interval: start again now.
			log.Warn("the run took longer than -every", "took", time.Since(start).Round(time.Second), "every", every)
			next = time.Now()
		}
		if code != 0 {
			next = time.Now().Add(wait)
			log.Warn("run failed; trying again", "at", next.Format(time.RFC3339))
		} else {
			log.Info("next run", "at", next.Format(time.RFC3339))
		}
		t := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			t.Stop()
			return 0
		case <-t.C:
		}
	}
}
