// SPDX-License-Identifier: AGPL-3.0-only

package schema_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// TestSchemaPacksValid loads every pack under schema-packs/ the way
// `ngcdbctl schema apply` does (shared definitions inlined, every type's
// schema compiled) and checks that each relationship type's end types are
// CI types in the same pack, so a pack applies on an empty server.
func TestSchemaPacksValid(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	root := filepath.Join(filepath.Dir(file), "..", "..", "schema-packs")
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		t.Run(e.Name(), func(t *testing.T) {
			pack, err := schema.LoadPaths(filepath.Join(root, e.Name()))
			require.NoError(t, err)
			assert.NotEmpty(t, pack.CITypes, "a pack defines at least one CI type")
			var types []string
			for _, ct := range pack.CITypes {
				types = append(types, ct.Name)
			}
			var rels []string
			for _, rt := range pack.RelationshipTypes {
				rels = append(rels, rt.Name, rt.InverseName)
				for _, end := range append(slices.Clone(rt.FromTypes), rt.ToTypes...) {
					assert.Contains(t, types, end, "relationship type %s names CI type %s, which the pack does not define", rt.Name, end)
				}
			}
			for _, rt := range pack.RelationshipTypes {
				for _, r := range rt.Rollups {
					for _, end := range append(slices.Clone(r.FromTypes), r.ToTypes...) {
						assert.Contains(t, types, end, "roll-up %s.%s names CI type %s, which the pack does not define", rt.Name, r.Name, end)
					}
					for _, step := range r.Steps() {
						for _, n := range step {
							assert.Contains(t, rels, n, "roll-up %s.%s steps across %s, which the pack does not define", rt.Name, r.Name, n)
						}
					}
				}
			}
		})
	}
	assert.NotZero(t, n, "no schema packs found under %s", root)
}
