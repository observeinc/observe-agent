package status

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/observeinc/observe-agent/internal/commands/util"
	"github.com/observeinc/observe-agent/internal/config"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/shirou/gopsutil/v3/host"
)

// Self-monitoring metrics GetAgentMetricsFromEndpoint reads from the collector's internal
// telemetry endpoint.
const (
	// HTTP request-duration histograms in seconds, from otelhttp.
	metricHTTPClientRequestDuration = "http_client_request_duration_seconds"
	metricHTTPServerRequestDuration = "http_server_request_duration_seconds"
	// The milliseconds histograms older agent versions served instead.
	metricLegacyHTTPClientDuration = "http_client_duration_milliseconds"
	metricLegacyHTTPServerDuration = "http_server_duration_milliseconds"

	metricReceiverAcceptedLogs   = "otelcol_receiver_accepted_log_records_total"
	metricReceiverRefusedLogs    = "otelcol_receiver_refused_log_records_total"
	metricExporterSentLogs       = "otelcol_exporter_sent_log_records_total"
	metricReceiverAcceptedPoints = "otelcol_receiver_accepted_metric_points_total"
	metricReceiverRefusedPoints  = "otelcol_receiver_refused_metric_points_total"
	metricExporterSentPoints     = "otelcol_exporter_sent_metric_points_total"
	metricReceiverAcceptedSpans  = "otelcol_receiver_accepted_spans_total"
	metricReceiverRefusedSpans   = "otelcol_receiver_refused_spans_total"
	metricExporterSentSpans      = "otelcol_exporter_sent_spans_total"

	// The collector records these only once an export fails; absent means no failures.
	metricExporterSendFailedLogs   = "otelcol_exporter_send_failed_log_records_total"
	metricExporterSendFailedPoints = "otelcol_exporter_send_failed_metric_points_total"
	metricExporterSendFailedSpans  = "otelcol_exporter_send_failed_spans_total"

	metricExporterQueueSize     = "otelcol_exporter_queue_size"
	metricProcessCPUSeconds     = "otelcol_process_cpu_seconds_total"
	metricProcessUptime         = "otelcol_process_uptime_seconds_total"
	metricProcessMemoryRSS      = "otelcol_process_memory_rss_bytes"
	metricProcessTotalSysMemory = "otelcol_process_runtime_total_sys_memory_bytes"
)

// metricAvailability says which agents serve a status metric.
type metricAvailability int

const (
	// servedByDefault metrics are served at the default internal telemetry level, normal.
	servedByDefault metricAvailability = iota
	// servedAtDetailed metrics are served only at internal_telemetry.metrics.level: detailed;
	// below it the collector drops them and status reports 0.
	servedAtDetailed
	// servedByOlderAgents names were served only by older agent versions; status reads them
	// when present.
	servedByOlderAgents
)

type statusMetric struct {
	name   string
	served metricAvailability
}

// statusMetrics lists every metric GetAgentMetricsFromEndpoint reads; the self-telemetry contract
// test checks it against a running agent.
var statusMetrics = []statusMetric{
	{metricHTTPClientRequestDuration, servedAtDetailed},
	{metricHTTPServerRequestDuration, servedAtDetailed},
	{metricLegacyHTTPClientDuration, servedByOlderAgents},
	{metricLegacyHTTPServerDuration, servedByOlderAgents},
	{metricReceiverAcceptedLogs, servedByDefault},
	{metricReceiverRefusedLogs, servedByDefault},
	{metricExporterSentLogs, servedByDefault},
	{metricExporterSendFailedLogs, servedByDefault},
	{metricReceiverAcceptedPoints, servedByDefault},
	{metricReceiverRefusedPoints, servedByDefault},
	{metricExporterSentPoints, servedByDefault},
	{metricExporterSendFailedPoints, servedByDefault},
	{metricReceiverAcceptedSpans, servedByDefault},
	{metricReceiverRefusedSpans, servedByDefault},
	{metricExporterSentSpans, servedByDefault},
	{metricExporterSendFailedSpans, servedByDefault},
	{metricExporterQueueSize, servedByDefault},
	{metricProcessCPUSeconds, servedByDefault},
	{metricProcessUptime, servedByDefault},
	{metricProcessMemoryRSS, servedByDefault},
	{metricProcessTotalSysMemory, servedByDefault},
}

type AgentStatus int64

const (
	NotRunning AgentStatus = iota
	Running    AgentStatus = iota
)

func (s AgentStatus) String() string {
	switch s {
	case NotRunning:
		return "NotRunning"
	case Running:
		return "Running"
	}
	return "Unknown"
}

type StatusData struct {
	Status          string
	OS              string
	Platform        string
	PlatformFamily  string
	PlatformVersion string
	KernelVersion   string
	KernelArch      string
	BootTime        string
	UpTime          string
	HostID          string
	Hostname        string
	AgentMetrics    AgentMetrics
}

type DataTypeStats struct {
	ReceiverAcceptedCount   int
	ReceiverRefusedCount    int
	ExporterSentCount       int
	ExporterSendFailedCount int
}

type AgentMetrics struct {
	ExporterQueueSize     float32
	CPUSeconds            float32
	MemoryUsed            float32
	TotalSysMemory        float32
	Uptime                float32
	AvgServerResponseTime float32
	AvgClientResponseTime float32
	LogsStats             DataTypeStats
	MetricsStats          DataTypeStats
	TracesStats           DataTypeStats
}

func bToMb(b float32) float32 {
	return b / 1024 / 1024
}

func GetAgentStatusFromHealthcheck(baseURL string, path string) (AgentStatus, error) {
	baseURL = util.ReplaceEnvString(baseURL)
	path = util.ReplaceEnvString(path)
	if len(path) == 0 || len(baseURL) == 0 {
		return NotRunning, errors.New("health_check endpoint and path must be provided")
	}
	URL := util.JoinUrl(baseURL, path)
	// The healthcheck extension is always http
	if !strings.Contains(URL, "://") {
		URL = "http://" + URL
	}

	c := &http.Client{}
	req, err := http.NewRequest("GET", URL, nil)
	if err != nil {
		return NotRunning, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return NotRunning, err
	}
	if resp.StatusCode == 200 {
		return Running, nil
	} else {
		return NotRunning, nil
	}
}

func getMetricsSum(metrics []*io_prometheus_client.Metric) float64 {
	sum := float64(0)
	for _, metric := range metrics {
		sum += metric.Counter.GetValue()
	}
	return sum
}

func GetAgentMetrics(conf *config.AgentConfig) (*AgentMetrics, error) {
	host := util.ReplaceEnvString(conf.InternalTelemetry.Metrics.Host)
	scheme, host, found := strings.Cut(host, "://")
	if !found {
		// If there is no scheme, default to http and put the host back to the original value
		host = scheme
		scheme = "http"
	}
	host = strings.TrimRight(host, ":/")
	port := conf.InternalTelemetry.Metrics.Port
	baseURL := net.JoinHostPort(host, strconv.Itoa(port))
	baseURL = scheme + "://" + baseURL
	return GetAgentMetricsFromEndpoint(baseURL)
}

func GetAgentMetricsFromEndpoint(baseURL string) (*AgentMetrics, error) {
	if len(baseURL) == 0 {
		return nil, errors.New("metrics endpoint must be provided")
	}
	URL := util.JoinUrl(baseURL, "/metrics")
	c := &http.Client{}
	req, err := http.NewRequest("GET", URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned %s", URL, resp.Status)
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	mf, err := parser.TextToMetricFamilies(resp.Body)
	if err != nil {
		return nil, err
	}

	agentMets := AgentMetrics{MetricsStats: DataTypeStats{}, TracesStats: DataTypeStats{}, LogsStats: DataTypeStats{}}
	agentMets.MetricsStats = DataTypeStats{}
	agentMets.TracesStats = DataTypeStats{}
	agentMets.LogsStats = DataTypeStats{}
	for _, v := range mf {
		if v.Type.String() != io_prometheus_client.MetricType_HISTOGRAM.String() {
			met := v.Metric[0]
			switch name := *v.Name; name {
			// Log-related metrics
			case metricReceiverAcceptedLogs:
				agentMets.LogsStats.ReceiverAcceptedCount = int(getMetricsSum(v.Metric))
			case metricReceiverRefusedLogs:
				agentMets.LogsStats.ReceiverRefusedCount = int(getMetricsSum(v.Metric))
			case metricExporterSentLogs:
				agentMets.LogsStats.ExporterSentCount = int(getMetricsSum(v.Metric))
			case metricExporterSendFailedLogs:
				agentMets.LogsStats.ExporterSendFailedCount = int(getMetricsSum(v.Metric))

			// Metric-related metrics
			case metricReceiverAcceptedPoints:
				agentMets.MetricsStats.ReceiverAcceptedCount = int(getMetricsSum(v.Metric))
			case metricReceiverRefusedPoints:
				agentMets.MetricsStats.ReceiverRefusedCount = int(getMetricsSum(v.Metric))
			case metricExporterSentPoints:
				agentMets.MetricsStats.ExporterSentCount = int(getMetricsSum(v.Metric))
			case metricExporterSendFailedPoints:
				agentMets.MetricsStats.ExporterSendFailedCount = int(getMetricsSum(v.Metric))

			// Trace-related metrics
			case metricReceiverAcceptedSpans:
				agentMets.TracesStats.ReceiverAcceptedCount = int(getMetricsSum(v.Metric))
			case metricReceiverRefusedSpans:
				agentMets.TracesStats.ReceiverRefusedCount = int(getMetricsSum(v.Metric))
			case metricExporterSentSpans:
				agentMets.TracesStats.ExporterSentCount = int(getMetricsSum(v.Metric))
			case metricExporterSendFailedSpans:
				agentMets.TracesStats.ExporterSendFailedCount = int(getMetricsSum(v.Metric))

			// General metrics
			case metricExporterQueueSize:
				agentMets.ExporterQueueSize = float32(met.Gauge.GetValue())
			case metricProcessCPUSeconds:
				agentMets.CPUSeconds = float32(getMetricsSum(v.Metric))
			case metricProcessUptime:
				agentMets.Uptime = float32(getMetricsSum(v.Metric))
			case metricProcessMemoryRSS:
				agentMets.MemoryUsed = bToMb(float32(met.Gauge.GetValue()))
			case metricProcessTotalSysMemory:
				agentMets.TotalSysMemory = bToMb(float32(met.Gauge.GetValue()))
			default:
			}
		}
	}
	agentMets.AvgClientResponseTime = averageMillis(mf, metricHTTPClientRequestDuration, metricLegacyHTTPClientDuration)
	agentMets.AvgServerResponseTime = averageMillis(mf, metricHTTPServerRequestDuration, metricLegacyHTTPServerDuration)
	return &agentMets, nil
}

// averageMillis returns the mean of a request-duration histogram in milliseconds across all its
// series, from the seconds histogram if served, else the legacy milliseconds one, else 0.
func averageMillis(mf map[string]*io_prometheus_client.MetricFamily, secondsName, legacyMillisName string) float32 {
	if family, ok := mf[secondsName]; ok {
		return float32(histogramMean(family) * 1000)
	}
	if family, ok := mf[legacyMillisName]; ok {
		return float32(histogramMean(family))
	}
	return 0
}

// histogramMean returns the total sum over the total count of every series; 0 with no samples.
func histogramMean(family *io_prometheus_client.MetricFamily) float64 {
	var sum float64
	var count uint64
	for _, m := range family.GetMetric() {
		sum += m.GetHistogram().GetSampleSum()
		count += m.GetHistogram().GetSampleCount()
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
}

func GetStatusData(conf *config.AgentConfig) (*StatusData, error) {
	agentMets, err := GetAgentMetrics(conf)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error getting agent metrics: ", err)
		agentMets = &AgentMetrics{}
	}
	hostInfo, err := host.Info()
	if err != nil {
		hostInfo = &host.InfoStat{}
	}
	hn, err := os.Hostname()
	if err != nil {
		hn = "unknown"
	}
	bt := time.Unix(int64(hostInfo.BootTime), 0)
	uptime, err := time.ParseDuration(strconv.FormatUint(hostInfo.Uptime, 10) + "s")
	if err != nil {
		uptime = time.Duration(0)
	}
	status, err := GetAgentStatusFromHealthcheck(conf.HealthCheck.Endpoint, conf.HealthCheck.Path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error receiving data from agent health check: ", err)
		status = NotRunning
	}

	data := StatusData{
		Status:          status.String(),
		BootTime:        bt.Format(time.RFC3339),
		UpTime:          uptime.Round(time.Second).String(),
		HostID:          hostInfo.HostID,
		Hostname:        hn,
		OS:              hostInfo.OS,
		Platform:        hostInfo.Platform,
		PlatformFamily:  hostInfo.PlatformFamily,
		PlatformVersion: hostInfo.PlatformVersion,
		KernelVersion:   hostInfo.KernelVersion,
		KernelArch:      hostInfo.KernelArch,
		AgentMetrics:    *agentMets,
	}
	return &data, nil
}
