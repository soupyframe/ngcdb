// SPDX-License-Identifier: AGPL-3.0-only

package pkgver

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCompare(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0},
		{"1.0", "1.1", -1},
		{"1.10", "1.9", 1},
		{"3.0.15", "3.0.2", 1},
		{"3.0.7-27.el9", "3.0.7-28.el9", -1},
		{"1:1.0", "2.0", 1},          // the epoch decides first
		{"0:2.0", "2.0", 0},          // epoch 0 is the default
		{"1.0~rc1", "1.0", -1},       // ~ sorts before the end
		{"1.0~rc1", "1.0~rc2", -1},   // ... and among itself
		{"1.0", "1.0.1", -1},         // fewer segments is older
		{"1.0a", "1.0", 1},           // extra letters are newer than nothing
		{"1.0a", "1.0.1", -1},        // ... but older than a number
		{"2.0", "2.0.0", -1},         //
		{"1.01", "1.1", 0},           // leading zeros don't count
		{"1.0-1ubuntu1", "1.0-1", 1}, // a Debian revision suffix
		{"3.0.2-0ubuntu1.15", "3.0.2-0ubuntu1.9", 1},
		{"1.2.3+dfsg", "1.2.3", 1},
		{"20240101", "999999999999999999999", -1}, // numbers of any length
	} {
		assert.Equal(t, tc.want, Compare(tc.a, tc.b), "%s vs %s", tc.a, tc.b)
		assert.Equal(t, -tc.want, Compare(tc.b, tc.a), "%s vs %s", tc.b, tc.a)
	}
}
