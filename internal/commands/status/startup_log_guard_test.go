package status

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// startupAllowlist is the reviewed list of lines the agent may log at startup, relative to the
// repository root. The integration suite's test_start applies the same file to each installed
// service.
const startupAllowlist = "observecol/testdata/startup_log_allowlist.yaml"

var startupAllowlistPath = filepath.Join("..", "..", "..", filepath.FromSlash(startupAllowlist))

// readyLine is the collector's last startup line, logged once every component has started.
const readyLine = "Everything is ready. Begin running and processing data."

type allowlistEntry struct {
	Pattern string `yaml:"pattern"`
	Reason  string `yaml:"reason"`
	// Until is the agent version from which the entry fails the guard.
	Until string `yaml:"until"`
	re    *regexp.Regexp
}

func loadStartupAllowlist(path string) ([]allowlistEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file struct {
		Allowlist []allowlistEntry `yaml:"allowlist"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	for i := range file.Allowlist {
		e := &file.Allowlist[i]
		if e.Pattern == "" || strings.TrimSpace(e.Reason) == "" {
			return nil, fmt.Errorf("entry %d needs a pattern and a reason", i)
		}
		if e.Until != "" {
			if _, err := parseVersion(e.Until); err != nil {
				return nil, fmt.Errorf("entry %q: %w", e.Pattern, err)
			}
		}
		if e.re, err = regexp.Compile(e.Pattern); err != nil {
			return nil, fmt.Errorf("entry %q: %w", e.Pattern, err)
		}
	}
	return file.Allowlist, nil
}

var versionCore = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// parseVersion returns the major, minor and patch numbers in a version such as v2.19.2 or
// 2.19.2-SNAPSHOT-abc123.
func parseVersion(v string) ([3]int, error) {
	var parsed [3]int
	m := versionCore.FindStringSubmatch(v)
	if m == nil {
		return parsed, fmt.Errorf("%q is not a version", v)
	}
	for i := range parsed {
		parsed[i], _ = strconv.Atoi(m[i+1])
	}
	return parsed, nil
}

func versionAtLeast(v, min [3]int) bool {
	for i := range v {
		if v[i] != min[i] {
			return v[i] > min[i]
		}
	}
	return true
}

var (
	consoleLevel   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\S*\t(\w+)\t`)
	mentionsLevel  = regexp.MustCompile(`(?i)\b(warn|warning|error|fatal|panic)\b`)
	problemLevels  = map[string]bool{"warn": true, "error": true, "dpanic": true, "panic": true, "fatal": true}
	unexpectedHint = "fix the cause, or add a reviewed entry (pattern, reason, until) to " + startupAllowlist
)

// isProblemLine reports whether a log line is a warning or worse. A line without a level, such
// as a plain stderr print, counts when it mentions one; an indented line continues a stack trace.
func isProblemLine(line string) bool {
	if m := consoleLevel.FindStringSubmatch(line); m != nil {
		return problemLevels[strings.ToLower(m[1])]
	}
	var entry struct {
		Level string `json:"level"`
	}
	if json.Unmarshal([]byte(line), &entry) == nil && entry.Level != "" {
		return problemLevels[strings.ToLower(entry.Level)]
	}
	return !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, " ") && mentionsLevel.MatchString(line)
}

// startupLines returns the lines up to and including the ready line, and whether it was found.
func startupLines(log string) ([]string, bool) {
	lines := strings.Split(strings.ReplaceAll(log, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if strings.Contains(line, readyLine) {
			return lines[:i+1], true
		}
	}
	return lines, false
}

// checkStartupLines returns each problem line that no entry allows, and each entry whose until
// the version under development has reached. That is the next minor release after version, the
// latest release, so an entry fails while its release is prepared rather than after it ships. An
// empty version skips the expiry check.
func checkStartupLines(lines []string, allowlist []allowlistEntry, version string) ([]string, error) {
	var problems []string
	if version != "" {
		v, err := parseVersion(version)
		if err != nil {
			return nil, err
		}
		developing := [3]int{v[0], v[1] + 1, 0}
		for _, e := range allowlist {
			if until, _ := parseVersion(e.Until); e.Until != "" && versionAtLeast(developing, until) {
				problems = append(problems, fmt.Sprintf("allowlist entry %q expires at %s, and the next "+
					"release after %s is %d.%d.0: fix the cause and remove the entry",
					e.Pattern, e.Until, version, developing[0], developing[1]))
			}
		}
	}
	for _, line := range lines {
		if !isProblemLine(line) {
			continue
		}
		allowed := false
		for _, e := range allowlist {
			if e.re.MatchString(line) {
				allowed = true
				break
			}
		}
		if !allowed {
			problems = append(problems, "unexpected startup line: "+line)
		}
	}
	return problems, nil
}

// agentReleaseVersion returns the latest release tag reachable from HEAD. Without one it returns
// "", except on CI where it fails.
func agentReleaseVersion(t *testing.T) string {
	out, err := exec.Command("git", "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*").Output()
	if err == nil {
		return strings.TrimSpace(string(out))
	}
	msg := fmt.Sprintf("no release tag reachable in this clone (git describe: %v), so allowlist "+
		"expiry is not checked; fetch the tags to check it", err)
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(msg)
	}
	t.Log(msg)
	return ""
}

// syncBuffer collects the agent's output while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startAgent runs the built agent on configPath, with its state under dir, until the test ends,
// and returns its output. A failed test logs that output.
func startAgent(t *testing.T, bin, dir, configPath string) *syncBuffer {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "filestorage"), 0o755))
	env := append(os.Environ(),
		"FILESTORAGE_PATH="+filepath.Join(dir, "filestorage"),
		"OBSERVE_AGENT_CONFIG_PATH="+configPath,
		"OTEL_LOG_LEVEL=info",
	)
	if runtime.GOOS == "linux" {
		// The Linux configs read journald; a stub journalctl keeps the host's journal, and access
		// to it, out of the test.
		stubDir := filepath.Join(dir, "bin")
		require.NoError(t, os.MkdirAll(stubDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(stubDir, "journalctl"), []byte("#!/bin/sh\nexec sleep 300\n"), 0o755))
		env = append(env, "PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	ctx, cancel := context.WithCancel(context.Background())
	output := &syncBuffer{}
	agent := exec.CommandContext(ctx, bin, "--observe-config", configPath, "start")
	agent.Env = env
	agent.Stdout, agent.Stderr = output, output
	if runtime.GOOS != "windows" {
		// Stop gracefully so the agent also stops the journalctl stub.
		agent.Cancel = func() error { return agent.Process.Signal(os.Interrupt) }
		agent.WaitDelay = 15 * time.Second
	}
	require.NoError(t, agent.Start())
	t.Cleanup(func() {
		cancel()
		_ = agent.Wait()
		if t.Failed() {
			t.Logf("agent output:\n%s", output.String())
		}
	})
	return output
}

// TestStartupLogGuard runs the built agent with most bundled config fragments enabled and fails
// on each warning or error it logs before it is ready that the allowlist does not cover, and on
// each allowlist entry past its until version. Upstream deprecations surface here as warnings,
// a release or more before the removal that breaks a config. Receivers already run while later
// components start, so process metrics stay off: their scrape errors depend on the host.
func TestStartupLogGuard(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the agent")
	}
	allowlist, err := loadStartupAllowlist(startupAllowlistPath)
	require.NoError(t, err)
	version := agentReleaseVersion(t)
	bin := agentBinary(t)

	server := httptest.NewServer(&sink{paths: map[int][]string{}})
	defer server.Close()
	dir := t.TempDir()
	hostLogs := filepath.Join(dir, "host-logs")
	require.NoError(t, os.MkdirAll(hostLogs, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostLogs, "app.log"), []byte("startup log guard\n"), 0o644))
	healthPort := freePort(t)
	agentConfig := fmt.Sprintf(`observe_url: %s/
token: "12345678901234567890:abcdefghijklmnopqrstuvwxyzABCDEF"
health_check:
  enabled: true
  endpoint: 127.0.0.1:%d
  path: /status
internal_telemetry:
  enabled: true
  metrics:
    enabled: true
    host: 127.0.0.1
    port: %d
forwarding:
  enabled: true
  endpoints:
    http: 127.0.0.1:%d
    grpc: 127.0.0.1:%d
host_monitoring:
  enabled: true
  logs:
    enabled: true
    include:
      - %s
  metrics:
    host:
      enabled: true
self_monitoring:
  enabled: true
  fleet:
    enabled: true
application:
  RED_metrics:
    enabled: true
  genai_metrics:
    enabled: true
agent_local_file_path: %s
`, server.URL, healthPort, freePort(t), freePort(t), freePort(t),
		strconv.Quote(filepath.Join(hostLogs, "*.log")), strconv.Quote(filepath.Join(dir, "agent_local_data.json")))
	configPath := filepath.Join(dir, "observe-agent.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(agentConfig), 0o600))

	output := startAgent(t, bin, dir, configPath)

	healthURL := fmt.Sprintf("http://127.0.0.1:%d", healthPort)
	require.Eventually(t, func() bool {
		s, err := GetAgentStatusFromHealthcheck(healthURL, "/status")
		return err == nil && s == Running
	}, 90*time.Second, 500*time.Millisecond, "agent never reported healthy")
	var lines []string
	require.Eventually(t, func() bool {
		var ready bool
		lines, ready = startupLines(output.String())
		return ready
	}, 10*time.Second, 100*time.Millisecond, "the agent never logged %q", readyLine)

	problems, err := checkStartupLines(lines, allowlist, version)
	require.NoError(t, err)
	if len(problems) > 0 {
		t.Errorf("startup log guard: %s\n%s", unexpectedHint, strings.Join(problems, "\n"))
	}
}

func TestCheckStartupLines(t *testing.T) {
	allowlist := []allowlistEntry{
		{Pattern: `"filelog" alias is deprecated`, Reason: "pending rename", Until: "2.21.0"},
		{Pattern: `scrape failed`, Reason: "no expiry"},
	}
	for i := range allowlist {
		allowlist[i].re = regexp.MustCompile(allowlist[i].Pattern)
	}
	lines := []string{
		"2026-12-01T12:06:33.764-0800\twarn\tbuilders/builders.go:40\t\"filelog\" alias is deprecated; use \"file_log\" instead",
		"2026-12-01T12:06:33.766-0800\tinfo\tservice/service.go:241\tStarting observe-agent... error_mode: propagate",
		"2026-12-01T12:06:33.767-0800\terror\tscraper/x.go:1\tscrape failed",
		`{"level":"warn","msg":"json encoded warning"}`,
		`{"level":"info","msg":"an error_mode info line"}`,
		"error applying feature gates: no such feature gate",
		"\tgo.opentelemetry.io/collector/otelcol/errors.go:12",
		"2026-12-01T12:06:34.000-0800\tdebug\tx/y.go:1\terror details at debug",
	}

	problems, err := checkStartupLines(lines, allowlist, "v2.19.2")
	require.NoError(t, err)
	assert.Equal(t, []string{
		"unexpected startup line: " + `{"level":"warn","msg":"json encoded warning"}`,
		"unexpected startup line: error applying feature gates: no such feature gate",
	}, problems)

	problems, err = checkStartupLines(lines[:1], allowlist, "2.20.1-SNAPSHOT-abc123")
	require.NoError(t, err)
	assert.Equal(t, []string{`allowlist entry "\"filelog\" alias is deprecated" expires at 2.21.0, and ` +
		`the next release after 2.20.1-SNAPSHOT-abc123 is 2.21.0: fix the cause and remove the entry`}, problems)

	problems, err = checkStartupLines(lines[:1], allowlist, "v2.19.9")
	require.NoError(t, err)
	assert.Empty(t, problems, "2.20.0 is still before the entry's until")

	problems, err = checkStartupLines(lines[:1], allowlist, "")
	require.NoError(t, err)
	assert.Empty(t, problems, "an unknown version skips the expiry check")
}

func TestStartupLines(t *testing.T) {
	lines, ready := startupLines("a\r\nb\t" + readyLine + "\r\nc\n")
	assert.True(t, ready)
	assert.Equal(t, []string{"a", "b\t" + readyLine}, lines)

	_, ready = startupLines("a\nb\n")
	assert.False(t, ready)
}

func TestStartupAllowlistLoads(t *testing.T) {
	_, err := loadStartupAllowlist(startupAllowlistPath)
	require.NoError(t, err)
}
