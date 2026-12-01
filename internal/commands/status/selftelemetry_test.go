package status

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exportPaths are the path suffixes the agent exports logs, traces and metrics to.
var exportPaths = []string{"/v1/logs", "/v1/traces", "/v1/prometheus"}

// testClient bounds every call the test makes to the agent.
var testClient = &http.Client{Timeout: 10 * time.Second}

// sink stands in for the Observe collection endpoint. While rejecting it answers 400, which the
// exporters treat as a permanent failure, so the send_failed counters get recorded.
type sink struct {
	mu        sync.Mutex
	rejecting bool
	paths     map[int][]string // request paths by the status code answered
}

func (s *sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	code := http.StatusOK
	if s.rejecting {
		code = http.StatusBadRequest
	}
	s.paths[code] = append(s.paths[code], r.URL.Path)
	w.WriteHeader(code)
}

func (s *sink) setRejecting(rejecting bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejecting = rejecting
}

// answeredAll reports whether the sink answered code to a request on every export path.
func (s *sink) answeredAll(code int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, suffix := range exportPaths {
		if !slices.ContainsFunc(s.paths[code], func(p string) bool { return strings.HasSuffix(p, suffix) }) {
			return false
		}
	}
	return true
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// agentBinary returns $OBSERVE_AGENT_TEST_BINARY when set (`make go-test` passes the binary it
// has just built), else a fresh build of the agent.
func agentBinary(t *testing.T) string {
	if bin := os.Getenv("OBSERVE_AGENT_TEST_BINARY"); bin != "" {
		// The stat also makes go test rerun, rather than replay, this test when bin is rebuilt.
		_, err := os.Stat(bin)
		require.NoError(t, err, "OBSERVE_AGENT_TEST_BINARY")
		return bin
	}
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	bin := filepath.Join(t.TempDir(), "observe-agent")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = filepath.Join(filepath.Dir(file), "..", "..", "..")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "go build: %s", out)
	return bin
}

const otlpLogs = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"self-telemetry contract"}}]}]}]}`
const otlpMetrics = `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"contract.gauge","gauge":{"dataPoints":[{"asDouble":1,"timeUnixNano":"%d"}]}}]}]}]}`
const otlpTraces = `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174","name":"contract","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d"}]}]}]}`

// forwardSample sends one log, metric point and span to the agent's OTLP/HTTP receiver.
func forwardSample(t *testing.T, httpPort int) {
	now := time.Now().UnixNano()
	forward := fmt.Sprintf("http://127.0.0.1:%d", httpPort)
	for path, body := range map[string]string{
		"/v1/logs":    otlpLogs,
		"/v1/metrics": fmt.Sprintf(otlpMetrics, now),
		"/v1/traces":  fmt.Sprintf(otlpTraces, now-int64(time.Millisecond), now),
	} {
		resp, err := testClient.Post(forward+path, "application/json", strings.NewReader(body))
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "forwarding %s", path)
	}
}

// TestSelfTelemetryContract runs the built agent with forwarding on and checks that its internal
// telemetry endpoint serves every metric `observe-agent status` reads, at the default telemetry
// level and at detailed. Upstream releases rename self-monitoring metrics without failing any
// fixture-based test, which leaves status reporting zeros.
func TestSelfTelemetryContract(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the agent")
	}
	bin := agentBinary(t)
	for _, level := range []string{"normal", "detailed"} {
		t.Run("level="+level, func(t *testing.T) { checkSelfTelemetry(t, bin, level) })
	}
}

func checkSelfTelemetry(t *testing.T, bin, level string) {
	backend := &sink{paths: map[int][]string{}}
	server := httptest.NewServer(backend)
	defer server.Close()

	healthPort, metricsPort, httpPort, grpcPort := freePort(t), freePort(t), freePort(t), freePort(t)
	dir := t.TempDir()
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
    level: %s
forwarding:
  enabled: true
  endpoints:
    http: 127.0.0.1:%d
    grpc: 127.0.0.1:%d
host_monitoring:
  enabled: false
self_monitoring:
  enabled: false
agent_local_file_path: %s
`, server.URL, healthPort, metricsPort, level, httpPort, grpcPort, filepath.Join(dir, "agent_local_data.json"))
	configPath := filepath.Join(dir, "observe-agent.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(agentConfig), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "filestorage"), 0o755))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var agentOutput bytes.Buffer
	agent := exec.CommandContext(ctx, bin, "--observe-config", configPath, "start")
	agent.Env = append(os.Environ(),
		"FILESTORAGE_PATH="+filepath.Join(dir, "filestorage"),
		"OBSERVE_AGENT_CONFIG_PATH="+configPath,
		"OTEL_LOG_LEVEL=info",
	)
	agent.Stdout, agent.Stderr = &agentOutput, &agentOutput
	require.NoError(t, agent.Start())
	defer func() {
		cancel()
		_ = agent.Wait()
		if t.Failed() {
			t.Logf("agent output:\n%s", agentOutput.String())
		}
	}()

	healthURL := fmt.Sprintf("http://127.0.0.1:%d", healthPort)
	require.Eventually(t, func() bool {
		s, err := GetAgentStatusFromHealthcheck(healthURL, "/status")
		return err == nil && s == Running
	}, 60*time.Second, 500*time.Millisecond, "agent never reported healthy")
	require.FileExists(t, filepath.Join(dir, "agent_local_data.json"),
		"the agent must keep its local data in the test's temp dir, not the host's")

	// Fail one round of exports so the send_failed counters exist, then let the next succeed.
	backend.setRejecting(true)
	forwardSample(t, httpPort)
	require.Eventually(t, func() bool { return backend.answeredAll(http.StatusBadRequest) },
		60*time.Second, 500*time.Millisecond, "the agent did not export to every path %v", exportPaths)
	backend.setRejecting(false)
	forwardSample(t, httpPort)
	require.Eventually(t, func() bool { return backend.answeredAll(http.StatusOK) },
		60*time.Second, 500*time.Millisecond, "the agent did not export to every path %v", exportPaths)

	var want, dropped []string
	for _, m := range statusMetrics {
		switch {
		case m.served == servedByDefault, m.served == servedAtDetailed && level == "detailed":
			want = append(want, m.name)
		case m.served == servedAtDetailed:
			dropped = append(dropped, m.name)
		}
	}
	metricsURL := fmt.Sprintf("http://127.0.0.1:%d", metricsPort)
	var names map[string]bool
	missing := want
	for deadline := time.Now().Add(30 * time.Second); len(missing) > 0 && time.Now().Before(deadline); time.Sleep(time.Second) {
		var err error
		if names, err = scrapeMetricNames(metricsURL + "/metrics"); err != nil {
			continue
		}
		missing = slices.DeleteFunc(slices.Clone(want), func(name string) bool { return names[name] })
	}
	assert.Empty(t, missing, "self-monitoring metrics that `observe-agent status` reads are not "+
		"served at level %s; update statusMetrics and the reads in statusretriever.go", level)
	for _, name := range dropped {
		assert.False(t, names[name], "%s is now served at level %s; mark it servedByDefault in statusMetrics",
			name, level)
	}

	metrics, err := GetAgentMetricsFromEndpoint(metricsURL)
	require.NoError(t, err)
	for signal, stats := range map[string]DataTypeStats{
		"logs":          metrics.LogsStats,
		"metric points": metrics.MetricsStats,
		"spans":         metrics.TracesStats,
	} {
		assert.Positive(t, stats.ReceiverAcceptedCount, "%s accepted", signal)
		assert.Positive(t, stats.ExporterSentCount, "%s sent", signal)
		assert.Positive(t, stats.ExporterSendFailedCount, "%s failed to send", signal)
	}
	assert.Positive(t, metrics.CPUSeconds, "process CPU seconds")
	assert.Positive(t, metrics.Uptime, "process uptime")
	assert.Positive(t, metrics.MemoryUsed, "process RSS")
	assert.Positive(t, metrics.TotalSysMemory, "process total sys memory")
	if level == "detailed" {
		assert.Positive(t, metrics.AvgServerResponseTime, "average server response time")
		assert.Positive(t, metrics.AvgClientResponseTime, "average client response time")
	} else {
		assert.Zero(t, metrics.AvgServerResponseTime, "the collector serves HTTP durations only at detailed")
		assert.Zero(t, metrics.AvgClientResponseTime, "the collector serves HTTP durations only at detailed")
	}
}

func scrapeMetricNames(url string) (map[string]bool, error) {
	resp, err := testClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(resp.Body)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(families))
	for name := range families {
		names[name] = true
	}
	return names, nil
}
