package config

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/observeinc/observe-agent/internal/commands/util/logger"
	"github.com/observeinc/observe-agent/observecol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updatePrintConfig = flag.Bool("update", false, "rewrite the print-config goldens under test/print-config/ for this OS")

// packageGOOS is the OS a package type's configs run on.
var packageGOOS = map[PackageType]string{MacOS: "darwin", Linux: "linux", Docker: "linux", Windows: "windows"}

// hostEnvVars are set from the test host when the agent's cobra initializer re-runs
// root.InitConfig ahead of print-config, so the goldens hold placeholders for them.
var hostEnvVars = []string{"OBSERVE_AGENT_INSTANCE_ID", "OBSERVE_AGENT_CONFIG_PATH"}

// TestPrintConfigSnapshot fails when the effective config of a bundled config changes. It runs
// the upstream print-config subcommand over the agent's settings, which fills in every component
// default, so a changed upstream default shows up as a diff. Defaults can depend on the OS, so
// each config runs only on its own OS.
func TestPrintConfigSnapshot(t *testing.T) {
	for _, test := range allSnapshotTests {
		goos := packageGOOS[test.packageType]
		if goos != runtime.GOOS {
			continue
		}
		t.Run(test.outputPath, func(t *testing.T) {
			setupConfig(t, test)
			ctx := logger.WithCtx(context.Background(), logger.GetNop())
			set, err := observecol.GetOtelCollectorSettings(ctx)
			require.NoError(t, err)
			cmd, err := observecol.NewCollectorCommand(set)
			require.NoError(t, err)
			var out bytes.Buffer
			cmd.SetOut(&out)
			// Test_ValidateOtelConfig validates these configs; validating here too would need
			// every configured path to exist.
			cmd.SetArgs([]string{"print-config", "--mode", "redacted", "--format", "yaml", "--validate=false"})
			require.NoError(t, cmd.Execute())
			got := out.String()
			for _, name := range hostEnvVars {
				if v := os.Getenv(name); v != "" {
					// A double-quoted YAML string escapes the backslashes of a Windows path.
					got = strings.ReplaceAll(got, strings.ReplaceAll(v, `\`, `\\`), "<"+name+">")
					got = strings.ReplaceAll(got, v, "<"+name+">")
				}
			}
			checkPrintConfigGolden(t, filepath.Join("test", "print-config", filepath.Base(test.outputPath)), got, goos)
		})
	}
}

// checkPrintConfigGolden compares got with the golden at path, or rewrites it under -update. On a
// missing or different golden it also writes got under $GOLDEN_OUT_DIR at its repository path, so
// that CI hands back the golden of an OS the developer may not have.
func checkPrintConfigGolden(t *testing.T, path, got, goos string) {
	if *updatePrintConfig {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	if err == nil && string(want) == got {
		return
	}
	if dir := os.Getenv("GOLDEN_OUT_DIR"); dir != "" {
		out := filepath.Join(dir, "internal", "commands", "config", path)
		require.NoError(t, os.MkdirAll(filepath.Dir(out), 0o755))
		require.NoError(t, os.WriteFile(out, []byte(got), 0o644))
	}
	regenerate := "go test ./internal/commands/config -run TestPrintConfigSnapshot -update (on " + goos +
		"), or take the file from the failed CI job's goldens artifact"
	require.NoError(t, err, "missing golden; create it with: %s", regenerate)
	assert.Equal(t, string(want), got, "the effective config changed: review every difference (a "+
		"changed default or a dropped key changes what the agent does, and usually needs an "+
		"upcoming_changes.yaml entry), then regenerate with: %s", regenerate)
}
