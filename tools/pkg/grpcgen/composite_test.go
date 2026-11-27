package grpcgen

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateCompositeServerIsIndependentOfEntryOrder(t *testing.T) {
	// Enough entries per package that an unstable package-only sort
	// (insertion sort below 12 elements) would reorder them.
	var entries []CompositeEntry
	for _, pkg := range []string{"wifi", "accounts", "telephony"} {
		for i := range 20 {
			entries = append(entries, CompositeEntry{
				Package:     pkg,
				GoType:      fmt.Sprintf("Type%02d", i),
				ServiceName: fmt.Sprintf("Type%02dService", i),
			})
		}
	}
	reversed := slices.Clone(entries)
	slices.Reverse(reversed)

	render := func(in []CompositeEntry) string {
		dir := t.TempDir()
		require.NoError(t, GenerateCompositeServer(in, dir, "example.com/proxy", "example.com/jni"))
		out, err := os.ReadFile(filepath.Join(dir, "grpc", "server", "server.go"))
		require.NoError(t, err)
		return string(out)
	}

	assert.Equal(t, render(entries), render(reversed))
}
