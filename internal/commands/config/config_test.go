/*
Copyright © 2024 NAME HERE <EMAIL ADDRESS>
*/
package config

import (
	"bytes"
	"context"
	"embed"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/observeinc/observe-agent/internal/commands/util/logger"
	"github.com/observeinc/observe-agent/internal/config"
	"github.com/observeinc/observe-agent/internal/connections"
	"github.com/observeinc/observe-agent/internal/connections/bundledconfig"
	"github.com/observeinc/observe-agent/internal/root"
	"github.com/observeinc/observe-agent/observecol"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type PackageType string

const MacOS = PackageType("macos")
const Linux = PackageType("linux")
const Windows = PackageType("windows")
const Docker = PackageType("docker")

type snapshotTest struct {
	agentConfigPath string
	otelConfigPath  string
	outputPath      string
	packageType     PackageType
}

var allSnapshotTests = []snapshotTest{
	// Tests with default agent config
	{
		agentConfigPath: "test/snap0-default-agent-config.yaml",
		outputPath:      "test/snap0-docker-output.yaml",
		packageType:     Docker,
	},
	{
		agentConfigPath: "test/snap0-default-agent-config.yaml",
		outputPath:      "test/snap0-linux-output.yaml",
		packageType:     Linux,
	},
	{
		agentConfigPath: "test/snap0-default-agent-config.yaml",
		outputPath:      "test/snap0-macos-output.yaml",
		packageType:     MacOS,
	},
	{
		agentConfigPath: "test/snap0-default-agent-config.yaml",
		outputPath:      "test/snap0-windows-output.yaml",
		packageType:     Windows,
	},
	// Tests with full agent config
	{
		agentConfigPath: "test/snap1-full-agent-config.yaml",
		outputPath:      "test/snap1-docker-output.yaml",
		packageType:     Docker,
	},
	{
		agentConfigPath: "test/snap1-full-agent-config.yaml",
		outputPath:      "test/snap1-linux-output.yaml",
		packageType:     Linux,
	},
	{
		agentConfigPath: "test/snap1-full-agent-config.yaml",
		outputPath:      "test/snap1-macos-output.yaml",
		packageType:     MacOS,
	},
	{
		agentConfigPath: "test/snap1-full-agent-config.yaml",
		outputPath:      "test/snap1-windows-output.yaml",
		packageType:     Windows,
	},
	// Tests with minimal agent config and OTel overrides
	{
		agentConfigPath: "test/snap2-empty-agent-config.yaml",
		otelConfigPath:  "test/snap2-otel-config.yaml",
		outputPath:      "test/snap2-macos-output.yaml",
		packageType:     MacOS,
	},
	{
		agentConfigPath: "test/snap2-empty-agent-config.yaml",
		otelConfigPath:  "test/snap2-otel-config.yaml",
		outputPath:      "test/snap2-windows-output.yaml",
		packageType:     Windows,
	},
	// Tests with sending_queue_batch enabled
	{
		agentConfigPath: "test/snap3-sending-queue-batch-agent-config.yaml",
		outputPath:      "test/snap3-docker-output.yaml",
		packageType:     Docker,
	},
	{
		agentConfigPath: "test/snap3-sending-queue-batch-agent-config.yaml",
		outputPath:      "test/snap3-linux-output.yaml",
		packageType:     Linux,
	},
	{
		agentConfigPath: "test/snap3-sending-queue-batch-agent-config.yaml",
		outputPath:      "test/snap3-macos-output.yaml",
		packageType:     MacOS,
	},
	{
		agentConfigPath: "test/snap3-sending-queue-batch-agent-config.yaml",
		outputPath:      "test/snap3-windows-output.yaml",
		packageType:     Windows,
	},
	// Tests with the recommended connection-portal settings
	{
		agentConfigPath: "test/snap4-recommended-settings-agent-config.yaml",
		outputPath:      "test/snap4-docker-output.yaml",
		packageType:     Docker,
	},
	{
		agentConfigPath: "test/snap4-recommended-settings-agent-config.yaml",
		outputPath:      "test/snap4-linux-output.yaml",
		packageType:     Linux,
	},
	{
		agentConfigPath: "test/snap4-recommended-settings-agent-config.yaml",
		outputPath:      "test/snap4-macos-output.yaml",
		packageType:     MacOS,
	},
	{
		agentConfigPath: "test/snap4-recommended-settings-agent-config.yaml",
		outputPath:      "test/snap4-windows-output.yaml",
		packageType:     Windows,
	},
}

// Test_ValidateOtelConfig builds every bundled config with the real component factories, so a
// config key that an upstream release removed or now rejects fails here instead of at startup.
// Each config validates only on its own OS: the unit test workflow runs the Linux and Docker
// configs in `make go-test`, and the macOS and Windows configs on their own runners.
func Test_ValidateOtelConfig(t *testing.T) {
	for _, test := range allSnapshotTests {
		// Skip environments that don't match the current OS; some OTel component behavior is OS-specific.
		switch test.packageType {
		case MacOS:
			if runtime.GOOS != "darwin" {
				continue
			}
		case Linux, Docker:
			if runtime.GOOS != "linux" {
				continue
			}
		case Windows:
			if runtime.GOOS != "windows" {
				continue
			}
		}
		t.Run(test.outputPath, func(t *testing.T) {
			if test.packageType == Docker {
				requireDockerRootPath(t)
			}
			runValidateTest(t, test)
		})
	}
}

// dockerRootPath is the hostmetrics root_path the Docker configs set; validation stats it.
const dockerRootPath = "/hostfs"

// requireDockerRootPath skips a Docker config when /hostfs is missing, as on most dev machines.
// On GitHub Actions it fails instead, so the workflow step that creates /hostfs cannot be
// dropped without notice.
func requireDockerRootPath(t *testing.T) {
	if _, err := os.Stat(dockerRootPath); err == nil {
		return
	}
	msg := "validating the Docker configs needs " + dockerRootPath + " (their hostmetrics " +
		"root_path); create it with: sudo ln -s / " + dockerRootPath
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(msg)
	}
	t.Skip(msg)
}

func runValidateTest(t *testing.T, test snapshotTest) {
	setupConfig(t, test)
	// The file_storage extension requires its directory to exist.
	t.Setenv("FILESTORAGE_PATH", t.TempDir())

	// Run the test
	ctx := logger.WithCtx(context.Background(), logger.GetNop())
	col, err := observecol.GetOtelCollector(ctx)
	require.NoError(t, err)
	err = col.DryRun(ctx)
	assert.NoError(t, err)
}

func Test_RenderOtelConfig(t *testing.T) {
	for _, test := range allSnapshotTests {
		t.Run(test.outputPath, func(t *testing.T) {
			runSnapshotTest(t, test)
		})
	}
}

func runSnapshotTest(t *testing.T, test snapshotTest) {
	setupConfig(t, test)

	// Run the test
	curPath := getCurPath()
	ctx := logger.WithCtx(context.Background(), logger.GetNop())
	var output bytes.Buffer
	err := PrintShortOtelConfig(ctx, &output)
	assert.NoError(t, err)
	expected, err := os.ReadFile(filepath.Join(curPath, test.outputPath))
	assert.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(string(expected)), strings.TrimSpace(output.String()))
}

func setupConfig(t *testing.T, test snapshotTest) {
	// Set the template overrides for all connections
	for _, conn := range connections.AllConnectionTypes {
		conn.ApplyOptions(connections.WithConfigTemplateOverrides(getTemplateOverrides(t, test.packageType)))
	}

	// Set config flags
	curPath := getCurPath()
	flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
	observecol.AddConfigFlags(flags)
	if test.otelConfigPath != "" {
		flags.Parse([]string{"--config", filepath.Join(curPath, test.otelConfigPath)})
	}
	viper.Reset()

	// Set agent local data path to a temporary directory BEFORE calling InitConfig
	// to avoid permission issues when setEnvVars is called during InitConfig
	tempDir := t.TempDir()
	testFilePath := filepath.Join(tempDir, "test_agent_data.json")
	originalPath := viper.GetString("agent_local_file_path")
	viper.Set("agent_local_file_path", testFilePath)
	t.Cleanup(func() {
		viper.Set("agent_local_file_path", originalPath)
	})

	root.CfgFile = filepath.Join(curPath, test.agentConfigPath)
	root.RootCmd.PersistentFlags().Set("config-mode", string(test.packageType))
	t.Cleanup(func() { root.RootCmd.PersistentFlags().Set("config-mode", "") })
	root.InitConfig()

	setEnvVars(t, test.packageType)
	cfg, err := config.AgentConfigFromViper(viper.GetViper())
	assert.NoError(t, err)
	assert.NoError(t, cfg.Validate())
}

func getTemplateOverrides(t *testing.T, packageType PackageType) map[string]embed.FS {
	switch packageType {
	case MacOS:
		return bundledconfig.MacOSTemplateFS
	case Linux:
		return bundledconfig.LinuxTemplateFS
	case Windows:
		return bundledconfig.WindowsTemplateFS
	case Docker:
		return bundledconfig.DockerTemplateFS
	default:
		t.Errorf("Unknown package type: %s", packageType)
		return nil
	}
}

func setEnvVars(t *testing.T, packageType PackageType) {
	assert.NoError(t, os.Setenv("TEST_ENV_VAR", "test-value"))
	// Set a predictable agent instance ID for tests
	assert.NoError(t, os.Setenv("OBSERVE_AGENT_INSTANCE_ID", "test-agent-instance-id"))
	assert.NoError(t, os.Setenv("OBSERVE_AGENT_ENVIRONMENT", string(packageType)))
	switch packageType {
	case MacOS:
		assert.NoError(t, os.Setenv("FILESTORAGE_PATH", "/var/lib/observe-agent/filestorage"))
		assert.NoError(t, os.Setenv("OBSERVE_AGENT_CONFIG_PATH", "/usr/local/observe-agent/observe-agent.yaml"))
	case Windows:
		assert.NoError(t, os.Setenv("FILESTORAGE_PATH", "C:\\ProgramData\\Observe\\observe-agent\\filestorage"))
		assert.NoError(t, os.Setenv("OBSERVE_AGENT_CONFIG_PATH", "C:\\Program Files\\Observe\\observe-agent\\observe-agent.yaml"))
	case Linux, Docker:
		assert.NoError(t, os.Setenv("FILESTORAGE_PATH", "/var/lib/observe-agent/filestorage"))
		assert.NoError(t, os.Setenv("OBSERVE_AGENT_CONFIG_PATH", "/etc/observe-agent/observe-agent.yaml"))
	default:
		t.Errorf("Unknown package type: %s", packageType)
	}

}

func Test_GenerateSnapshots(t *testing.T) {
	t.Skip("Unskip to regenerate snapshot output files")
	for _, test := range allSnapshotTests {
		t.Run(test.outputPath, func(t *testing.T) {
			setupConfig(t, test)
			curPath := getCurPath()
			ctx := logger.WithCtx(context.Background(), logger.GetNop())
			var output bytes.Buffer
			err := PrintShortOtelConfig(ctx, &output)
			assert.NoError(t, err)
			err = os.WriteFile(filepath.Join(curPath, test.outputPath), output.Bytes(), 0644)
			assert.NoError(t, err)
		})
	}
}

func getCurPath() string {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		panic("Failed to get current path")
	}
	return path.Dir(filename)
}
