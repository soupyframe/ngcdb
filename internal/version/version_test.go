// SPDX-License-Identifier: AGPL-3.0-only

package version

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLinkerValuesWin(t *testing.T) {
	v, c := Version, Commit
	t.Cleanup(func() { Version, Commit = v, c })
	Version, Commit = "v1.2.3", "abc123"
	assert.Equal(t, Info{Version: "v1.2.3", Commit: "abc123"}, Get())
	assert.Equal(t, "v1.2.3 (abc123)", String())
}

func TestDefault(t *testing.T) {
	assert.NotEmpty(t, Get().Version)
}
