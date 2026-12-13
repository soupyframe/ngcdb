// SPDX-License-Identifier: AGPL-3.0-only

package schedule

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestLoopRunsUntilCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var starts []time.Time
	code := loop(ctx, 20*time.Millisecond, time.Millisecond, quiet, func() int {
		starts = append(starts, time.Now())
		if len(starts) == 3 {
			cancel()
		}
		return 0
	})
	assert.Equal(t, 0, code)
	assert.Len(t, starts, 3)
	assert.GreaterOrEqual(t, starts[1].Sub(starts[0]), 20*time.Millisecond, "waits the interval after a good run")
}

func TestLoopStopsOnUsage(t *testing.T) {
	calls := 0
	code := loop(context.Background(), time.Hour, time.Hour, quiet, func() int { calls++; return Usage })
	assert.Equal(t, Usage, code)
	assert.Equal(t, 1, calls)
}

func TestLoopRetriesFailuresSooner(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var starts []time.Time
	codes := []int{1, 1, 0, 0}
	start := time.Now()
	loop(ctx, 200*time.Millisecond, 10*time.Millisecond, quiet, func() int {
		starts = append(starts, time.Now())
		if len(starts) == len(codes) {
			cancel()
		}
		return codes[len(starts)-1]
	})
	assert.Len(t, starts, 4)
	// Two failures retried after 10 ms and 20 ms, well before the interval.
	assert.Less(t, starts[2].Sub(start), 150*time.Millisecond)
	assert.GreaterOrEqual(t, starts[2].Sub(starts[1]), 20*time.Millisecond, "the retry wait doubles")
	assert.GreaterOrEqual(t, starts[3].Sub(starts[2]), 200*time.Millisecond, "after a good run, the interval again")
}
