package status

import (
	_ "embed"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//go:embed testfixtures/testmetrics
var testmetrics []byte

func TestGetAgentStatusFromHealthcheck(t *testing.T) {
	var tests = []struct {
		name         string
		responseCode int
		want         AgentStatus
	}{
		{
			name:         "Negative Case",
			responseCode: 404,
			want:         NotRunning,
		},
		{
			name:         "Positive Case",
			responseCode: 200,
			want:         Running,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.responseCode)
			}))
			defer server.Close()

			status, err := GetAgentStatusFromHealthcheck(server.URL, "/status")
			if err != nil {
				t.Error(err)
			}
			if status != tt.want {
				t.Errorf("Expected %s, got %d", tt.want, status)
			}
		})
	}
}

func TestGetAgentMetricsFromEndpoint(t *testing.T) {
	var tests = []struct {
		name         string
		responseCode int
		responseBody []byte
		want         *AgentMetrics
	}{
		{
			name:         "Negative Case",
			responseCode: 404,
			responseBody: []byte(""),
			want:         nil,
		},
		{
			name:         "Positive Case",
			responseCode: 200,
			responseBody: testmetrics,
			want: &AgentMetrics{
				ExporterQueueSize:     0,
				CPUSeconds:            33.56488,
				MemoryUsed:            82.53125,
				TotalSysMemory:        39.034195,
				Uptime:                464.06854,
				AvgClientResponseTime: 134.806,
				AvgServerResponseTime: 0.12955,
				MetricsStats: DataTypeStats{
					ReceiverAcceptedCount:   7066,
					ReceiverRefusedCount:    0,
					ExporterSentCount:       7210,
					ExporterSendFailedCount: 0,
				},
				TracesStats: DataTypeStats{
					ReceiverAcceptedCount:   6670,
					ReceiverRefusedCount:    0,
					ExporterSentCount:       6670,
					ExporterSendFailedCount: 0,
				},
				LogsStats: DataTypeStats{
					ReceiverAcceptedCount:   1235,
					ReceiverRefusedCount:    0,
					ExporterSentCount:       1235,
					ExporterSendFailedCount: 0,
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.responseCode)
				w.Write(tt.responseBody)
			}))
			defer server.Close()

			agentMets, err := GetAgentMetricsFromEndpoint(server.URL)
			if tt.want == nil {
				if err == nil {
					t.Errorf("Expected an error for HTTP %d, got %#v", tt.responseCode, agentMets)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if *agentMets != *tt.want {
				t.Errorf("Expected %#v, got %#v", tt.want, agentMets)
			}
		})
	}
}

// The current otelhttp histograms are in seconds, with one series per route and status code.
const requestDurationMetrics = `# TYPE http_server_request_duration_seconds histogram
http_server_request_duration_seconds_bucket{http_route="/v1/logs",le="+Inf"} 1
http_server_request_duration_seconds_sum{http_route="/v1/logs"} 0.003
http_server_request_duration_seconds_count{http_route="/v1/logs"} 1
http_server_request_duration_seconds_bucket{http_route="/v1/traces",le="+Inf"} 3
http_server_request_duration_seconds_sum{http_route="/v1/traces"} 0.009
http_server_request_duration_seconds_count{http_route="/v1/traces"} 3
# TYPE http_server_duration_milliseconds histogram
http_server_duration_milliseconds_bucket{le="+Inf"} 1
http_server_duration_milliseconds_sum 500
http_server_duration_milliseconds_count 1
# TYPE http_client_request_duration_seconds histogram
http_client_request_duration_seconds_bucket{le="+Inf"} 2
http_client_request_duration_seconds_sum 0.25
http_client_request_duration_seconds_count 2
`

func TestGetAgentMetricsFromEndpointRequestDurations(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(requestDurationMetrics))
	}))
	defer server.Close()

	agentMets, err := GetAgentMetricsFromEndpoint(server.URL)
	require.NoError(t, err)
	// Averaged over every series and converted to ms; the legacy histogram is ignored.
	assert.InDelta(t, 3, agentMets.AvgServerResponseTime, 1e-4)
	assert.InDelta(t, 125, agentMets.AvgClientResponseTime, 1e-4)
}
