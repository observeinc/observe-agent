package status

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// agentBinary returns $OBSERVE_AGENT_TEST_BINARY when set, else a fresh build of the agent.
func agentBinary(t *testing.T) string {
	if bin := os.Getenv("OBSERVE_AGENT_TEST_BINARY"); bin != "" {
		// The stat also makes go test rerun, rather than replay, a test when bin is rebuilt.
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

// sink stands in for the Observe collection endpoint. While rejecting it answers 400, which the
// exporters treat as a permanent failure.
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

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
