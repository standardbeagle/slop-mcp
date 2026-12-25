package registry

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// defaultHeaderWait bounds how long a streamable HTTP server may take to begin
// its answer to the two requests below.
const defaultHeaderWait = 5 * time.Second

// headerWaitFor leaves half of an MCP's timeout to the rest of the connect.
func (r *Registry) headerWaitFor(cfg config.MCPConfig) time.Duration {
	return min(r.headerWait, GetConnectionTimeout(cfg)/2)
}

// headerTimeout bounds the wait for response headers where the SDK does not, in
// one streamable HTTP session:
//
//   - The GET that opens the server's own event stream. Connecting waits for it,
//     so a server that holds back the headers would block the connect, and with
//     it every call to that MCP, for good. It is answered as by a server without
//     such a stream (405): the stream is optional, and some servers send its
//     headers only with the first event. The SDK can leave it out altogether, but
//     servers use it to ask whether we are still there. Nobody waits for the GETs that resume a
//     stream, so those keep their time.
//   - The DELETE that ends the session.
//
// The body, once there, may take forever.
type headerTimeout struct {
	base   http.RoundTripper
	wait   time.Duration
	opened atomic.Bool // the first GET has its answer
}

func (t *headerTimeout) RoundTrip(req *http.Request) (*http.Response, error) {
	opening := req.Method == http.MethodGet && req.Header.Get("Last-Event-ID") == "" && !t.opened.Load()
	if !opening && req.Method != http.MethodDelete {
		return t.base.RoundTrip(req)
	}
	ctx, cancel := context.WithCancel(req.Context())
	timer := time.AfterFunc(t.wait, cancel)
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if timer.Stop() {
		if err != nil {
			cancel()
			return nil, err
		}
		// After a redirect or a refused login, the same GET comes once more.
		again := resp.StatusCode >= 300 && resp.StatusCode < 400 || asksForLogin(resp)
		if opening && !again {
			t.opened.Store(true)
		}
		resp.Body = &cancelBody{resp.Body, cancel}
		return resp, nil
	}
	// The timer cancelled the request, perhaps just as the headers came.
	if err == nil {
		_ = resp.Body.Close()
	}
	if !opening || req.Context().Err() != nil {
		return nil, fmt.Errorf("no answer to %s within %s", req.Method, t.wait)
	}
	t.opened.Store(true)
	return &http.Response{
		Status:     "405 " + http.StatusText(http.StatusMethodNotAllowed),
		StatusCode: http.StatusMethodNotAllowed,
		Proto:      "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:  make(http.Header),
		Body:    http.NoBody,
		Request: req,
	}, nil
}

// cancelBody releases the request's context when its response is closed.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
