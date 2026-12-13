// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// Each source's newest committed run counts; failed and running ones don't.
func TestLastIngestSuccess(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	run := func(source string) string {
		id, err := st.StartIngestRun(ctx, source, "token:"+source, "snapshot", `{"k":"v"}`, []byte(`{"k":"v"}`))
		require.NoError(t, err)
		return id
	}
	finish := func(id string, errs []ingest.ItemError) {
		require.NoError(t, st.FinishIngestRun(ctx, id, ingest.Counts{}, errs, nil))
	}

	before := time.Now().Add(-time.Second)
	finish(run("tel-ok"), nil)
	finish(run("tel-partial"), []ingest.ItemError{{Index: 0, Error: "bad"}})
	require.NoError(t, st.FailIngestRun(ctx, run("tel-failed"), ingest.Counts{}, errors.New("boom")))
	run("tel-running")
	okThenFailed := run("tel-mixed")
	finish(okThenFailed, nil)
	require.NoError(t, st.FailIngestRun(ctx, run("tel-mixed"), ingest.Counts{}, errors.New("boom")))

	got, err := st.LastIngestSuccess(ctx)
	require.NoError(t, err)
	for _, src := range []string{"tel-ok", "tel-partial", "tel-mixed"} {
		if assert.Contains(t, got, src) {
			assert.True(t, got[src].After(before), src)
		}
	}
	assert.NotContains(t, got, "tel-failed")
	assert.NotContains(t, got, "tel-running")
}
