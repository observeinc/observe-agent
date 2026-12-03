package observecol

import (
	"bytes"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const componentsSnapshotPath = "testdata/components.yaml"

// TestComponentsSnapshot fails when a collector upgrade adds, removes or renames a component,
// moves it to another module, or changes its stability for a signal. It runs the upstream
// components subcommand over the agent's factories.
func TestComponentsSnapshot(t *testing.T) {
	cmd, err := NewCollectorCommand(CollectorSettings(nil))
	require.NoError(t, err)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"components"})
	require.NoError(t, cmd.Execute())
	got := out.String()

	if *updateSnapshots {
		require.NoError(t, os.WriteFile(componentsSnapshotPath, []byte(got), 0o644))
		return
	}
	want, err := os.ReadFile(componentsSnapshotPath)
	require.NoError(t, err, "run: go test ./observecol -run TestComponentsSnapshot -update")
	assert.Equal(t, string(want), got,
		"components changed: review each added, removed or renamed component and each stability "+
			"change (a renamed type breaks configs that use the old name once its alias goes), then "+
			"regenerate with: go test ./observecol -run TestComponentsSnapshot -update")
}
