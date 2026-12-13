// SPDX-License-Identifier: AGPL-3.0-only

package schema_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/soupyframe/ngcdb/internal/schema"
)

func TestLineDiff(t *testing.T) {
	a := "name: vm\nversion: 1\nkeys: [a]\n"
	b := "name: vm\nversion: 2\nkeys: [a]\nnew: x\n"
	assert.Equal(t, []schema.DiffLine{
		{Op: " ", Text: "name: vm"},
		{Op: "-", Text: "version: 1"},
		{Op: "+", Text: "version: 2"},
		{Op: " ", Text: "keys: [a]"},
		{Op: "+", Text: "new: x"},
	}, schema.LineDiff(a, b, true))
	assert.Equal(t, []schema.DiffLine{
		{Op: "-", Text: "version: 1"},
		{Op: "+", Text: "version: 2"},
		{Op: "+", Text: "new: x"},
	}, schema.LineDiff(a, b, false))
	assert.Equal(t, []schema.DiffLine{{Op: "+", Text: "x"}}, schema.LineDiff("", "x\n", true))
	assert.Empty(t, schema.LineDiff("same\n", "same", false))
}
