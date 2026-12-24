package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// connectOneAtATime connects a hanging server that answers no ping before its
// test is over, as if it did one thing at a time. pinged hears of each ping.
func connectOneAtATime(t *testing.T, r *Registry, name string) (running <-chan struct{}, answer func(), pinged <-chan struct{}) {
	t.Helper()
	pings, over := make(chan struct{}, 10), make(chan struct{})
	running, answer = connectHangingServer(t, r, name, func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "ping" {
				pings <- struct{}{}
				<-over
			}
			return next(ctx, method, req)
		}
	})
	t.Cleanup(func() { close(over) })
	return running, answer, pings
}

func TestHealthCheck_KeepsABusyServer(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.pingTimeout = 50 * time.Millisecond
	running, answer, _ := connectOneAtATime(t, r, "srv")
	call := callInBackground(r, "srv", "hang")
	<-running

	results := r.HealthCheck(context.Background(), "srv")
	require.Len(t, results, 1)
	assert.Equal(t, HealthStatusBusy, results[0].Status)
	assert.Equal(t, StateConnected, r.GetState("srv"))
	status, _, _ := r.GetHealthStatus("srv")
	assert.Equal(t, HealthStatusBusy, status)

	answer()
	got := receive(t, call, "the call got no answer")
	require.NoError(t, got.err)
	assert.Equal(t, "done", got.value)

	// With nothing to do it has no excuse.
	results = r.HealthCheck(context.Background(), "srv")
	require.Len(t, results, 1)
	assert.Equal(t, HealthStatusUnhealthy, results[0].Status)
	assert.Equal(t, StateError, r.GetState("srv"))
}

func callsOf(r *Registry, name string) *callSet {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return &r.connections[name].calls
}

// letTimePass makes everything look maxBusy older.
func letTimePass(calls *callSet) {
	calls.mu.Lock()
	defer calls.mu.Unlock()
	calls.since = calls.since.Add(-maxBusy)
	calls.idle = calls.idle.Add(-maxBusy)
}

// A call that began after the ping, and is over before its time, counts too.
func TestHealthCheck_CountsCallsBegunMeanwhile(t *testing.T) {
	var calls callSet
	before := calls.activity()
	assert.False(t, calls.busySince(before))
	_, end := calls.begin(context.Background())
	end()
	assert.True(t, calls.busySince(before))
}

// Calls that all time out must not keep a dead server connected for good.
func TestHealthCheck_ClosesAServerThatAnswersNothing(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.pingTimeout = 50 * time.Millisecond
	running, _, _ := connectOneAtATime(t, r, "srv")
	callInBackground(r, "srv", "hang")
	<-running
	letTimePass(callsOf(r, "srv"))
	callInBackground(r, "srv", "hang") // asking again gives it no more time
	<-running

	r.HealthCheck(context.Background(), "srv")
	assert.Equal(t, StateError, r.GetState("srv"))
}

// The time an idle server had nothing to answer does not count against it.
func TestHealthCheck_KeepsAServerBusyAfterALongPause(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.pingTimeout = 50 * time.Millisecond
	running, _, _ := connectOneAtATime(t, r, "srv")
	_, err := r.ExecuteTool(context.Background(), "srv", "no_such_tool", nil)
	require.Error(t, err, "an error is an answer too")
	letTimePass(callsOf(r, "srv"))
	callInBackground(r, "srv", "hang")
	<-running

	r.HealthCheck(context.Background(), "srv")
	assert.Equal(t, StateConnected, r.GetState("srv"))
}

// Nor does a pause after a call that was given up. Such calls add up, though.
func TestHealthCheck_CountsOnlyTheTimeOfCalls(t *testing.T) {
	var calls callSet
	_, end := calls.begin(context.Background())
	end()
	letTimePass(&calls)
	before := calls.activity()
	_, end = calls.begin(context.Background())
	assert.True(t, calls.busySince(before), "after a pause")
	letTimePass(&calls)
	end()
	_, end = calls.begin(context.Background())
	assert.False(t, calls.busySince(before), "after a long call without an answer")

	calls.gotAnswer()
	letTimePass(&calls)
	_, endOther := calls.begin(context.Background())
	defer endOther()
	defer end()
	assert.False(t, calls.busySince(before), "one more call beside one that hangs")
}

// What a proxy says, or the SDK about a request that did not get through, is no
// sign of life.
func TestHealthCheck_AFailedRequestIsNoAnswer(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	var down atomic.Bool
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return pingServer() }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if down.Load() {
			http.Error(w, "no backend", http.StatusBadGateway)
			return
		}
		handler.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close) // after the client, whose event stream it waits for
	require.NoError(t, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL}))
	calls := callsOf(r, "srv")
	owing := func() bool { calls.mu.Lock(); defer calls.mu.Unlock(); return calls.owing }

	_, err := r.ExecuteTool(context.Background(), "srv", "ping", nil)
	require.NoError(t, err)
	assert.False(t, owing())
	down.Store(true)
	_, err = r.ExecuteTool(context.Background(), "srv", "ping", nil)
	require.ErrorContains(t, err, "Bad Gateway")
	assert.True(t, owing())
}

// Whoever asked may give up, or the background check may be stopped.
func TestHealthCheck_CancelIsNotAServerFailure(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	_, _, pinged := connectOneAtATime(t, r, "srv")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan []HealthCheckResult, 1)
	go func() { done <- r.HealthCheck(ctx, "srv") }()
	<-pinged
	cancel()
	receive(t, done, "the check does not end")
	assert.Equal(t, StateConnected, r.GetState("srv"))
}
