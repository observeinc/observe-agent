package status

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang/snappy"
	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/prometheus/prompb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
)

// hostMetrics are host metrics that the bundled host monitoring config sends on every OS, as the
// Prometheus remote write names the Observe collection endpoint receives.
var hostMetrics = []string{
	"system_cpu_utilization_ratio",
	"system_memory_usage_bytes",
	"system_filesystem_usage_bytes",
	"system_network_io_bytes_total",
}

// hostLabels are the resource attributes every host metric series carries as labels.
var hostLabels = []string{"host_name", "os_type"}

// observeCapture stands in for the Observe collection endpoint and keeps what the agent exports:
// the series and labels of each remote write, the log bodies of each OTLP request, and every
// problem with a request.
type observeCapture struct {
	token string

	mu       sync.Mutex
	series   map[string]map[string]string // labels of the latest sample, by metric name
	logs     []string
	problems []string
}

func (c *observeCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.problems = append(c.problems, fmt.Sprintf("%s: reading the body: %v", r.URL.Path, err))
	}
	if got, want := r.Header.Get("Authorization"), "Bearer "+c.token; got != want {
		c.problems = append(c.problems, fmt.Sprintf("%s: authorization %q, want the configured token", r.URL.Path, got))
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/v1/prometheus"):
		err = c.addSeries(body)
	case strings.HasSuffix(r.URL.Path, "/v1/logs"):
		err = c.addLogs(r.Header.Get("Content-Encoding"), body)
	}
	if err != nil {
		c.problems = append(c.problems, fmt.Sprintf("%s: %v", r.URL.Path, err))
	}
	w.WriteHeader(http.StatusOK)
}

func (c *observeCapture) addSeries(body []byte) error {
	raw, err := snappy.Decode(nil, body)
	if err != nil {
		return fmt.Errorf("decoding the remote write: %w", err)
	}
	var req prompb.WriteRequest
	if err := req.Unmarshal(raw); err != nil {
		return fmt.Errorf("unmarshaling the remote write: %w", err)
	}
	for _, ts := range req.Timeseries {
		labels := map[string]string{}
		for _, l := range ts.Labels {
			labels[l.Name] = l.Value
		}
		c.series[labels["__name__"]] = labels
	}
	return nil
}

func (c *observeCapture) addLogs(encoding string, body []byte) error {
	if encoding == "zstd" {
		dec, err := zstd.NewReader(nil)
		if err != nil {
			return err
		}
		defer dec.Close()
		if body, err = dec.DecodeAll(body, nil); err != nil {
			return fmt.Errorf("decoding the logs: %w", err)
		}
	}
	req := plogotlp.NewExportRequest()
	if err := req.UnmarshalProto(body); err != nil {
		return fmt.Errorf("unmarshaling the logs: %w", err)
	}
	resourceLogs := req.Logs().ResourceLogs()
	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			records := scopeLogs.At(j).LogRecords()
			for k := 0; k < records.Len(); k++ {
				c.logs = append(c.logs, records.At(k).Body().AsString())
			}
		}
	}
	return nil
}

func (c *observeCapture) hasLog(marker string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, body := range c.logs {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

// missingMetrics returns the wanted metrics that no remote write has carried yet.
func (c *observeCapture) missingMetrics(want []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var missing []string
	for _, name := range want {
		if _, ok := c.series[name]; !ok {
			missing = append(missing, name)
		}
	}
	return missing
}

func (c *observeCapture) label(metric, name string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.series[metric][name]
}

func (c *observeCapture) received() (names []string, problems []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name := range c.series {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, append([]string(nil), c.problems...)
}

// TestDataArrival runs the built agent with host monitoring against a fake Observe endpoint and
// checks that host metrics and a log line arrive, on the paths and with the credentials Observe
// expects. A config that validates and starts can still export nothing: a renamed exporter option
// or a dropped pipeline leaves every other test green.
func TestDataArrival(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the agent")
	}
	bin := agentBinary(t)
	const token = "12345678901234567890:abcdefghijklmnopqrstuvwxyzABCDEF"
	capture := &observeCapture{token: token, series: map[string]map[string]string{}}
	server := httptest.NewServer(capture)
	defer server.Close()

	dir := t.TempDir()
	hostLogs := filepath.Join(dir, "host-logs")
	require.NoError(t, os.MkdirAll(hostLogs, 0o755))
	logFile := filepath.Join(hostLogs, "app.log")
	healthPort := freePort(t)
	agentConfig := fmt.Sprintf(`observe_url: %s/
token: %q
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
  enabled: false
self_monitoring:
  enabled: false
host_monitoring:
  enabled: true
  logs:
    enabled: true
    include:
      - %s
  metrics:
    host:
      enabled: true
agent_local_file_path: %s
`, server.URL, token, healthPort, freePort(t), strconv.Quote(logFile),
		strconv.Quote(filepath.Join(dir, "agent_local_data.json")))
	configPath := filepath.Join(dir, "observe-agent.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(agentConfig), 0o600))
	startAgent(t, bin, dir, configPath)

	healthURL := fmt.Sprintf("http://127.0.0.1:%d", healthPort)
	require.Eventually(t, func() bool {
		s, err := GetAgentStatusFromHealthcheck(healthURL, "/status")
		return err == nil && s == Running
	}, 90*time.Second, 500*time.Millisecond, "agent never reported healthy")

	// The file log receiver reads new lines only, so keep writing until one arrives.
	marker := fmt.Sprintf("data-arrival-%d", time.Now().UnixNano())
	file, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	require.NoError(t, err)
	defer file.Close()
	require.Eventually(t, func() bool {
		_, err := fmt.Fprintln(file, marker)
		return err == nil && capture.hasLog(marker)
	}, 60*time.Second, time.Second, "the log line never reached the endpoint")

	// CPU utilization needs two scrapes, 60 seconds apart.
	require.Eventually(t, func() bool {
		return len(capture.missingMetrics(hostMetrics)) == 0
	}, 150*time.Second, time.Second, "host metrics never reached the endpoint")

	names, problems := capture.received()
	assert.Empty(t, problems, "requests the endpoint could not accept")
	for _, name := range hostMetrics {
		for _, label := range hostLabels {
			assert.NotEmpty(t, capture.label(name, label), "%s lacks the %s label; received: %v", name, label, names)
		}
	}
}
