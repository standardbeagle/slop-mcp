package registry

import (
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The SDK reports some failures of its own as JSON-RPC errors with these codes,
// which lie in the range that servers use for theirs.
const (
	codeClientClosing = -32003
	codeServerClosing = -32004
	codeRejected      = -32005
)

// serverAnswer returns the error a server answered a request with, or nil if err
// is about the way there and back: the request did not get through, got an HTTP
// error, or the connection ended. A server that answers is alive, whatever its
// error says: "connection refused" may be about its own backend.
func serverAnswer(err error) *jsonrpc.Error {
	// The SDK takes an answer with the code of its own closing errors for one of
	// them, and keeps only the text. Its own begin with the texts below.
	if errors.Is(err, mcp.ErrConnectionClosed) {
		_, call, ok := strings.Cut(err.Error(), mcp.ErrConnectionClosed.Error()+": calling ")
		if !ok {
			return nil
		}
		_, message, ok := strings.Cut(call, `": `)
		if !ok {
			return nil
		}
		// Its own have nothing behind the text, or a colon and the reason. A
		// server that says the same is taken at its word: the next call dials.
		if text, _, _ := strings.Cut(message, ": "); text == "client is closing" || text == "server is closing" {
			return nil
		}
		return &jsonrpc.Error{Code: codeServerClosing, Message: message}
	}
	var answer *jsonrpc.Error
	if !errors.As(err, &answer) {
		return nil
	}
	switch answer.Code {
	case codeClientClosing, codeServerClosing: // see above for those of a server
		return nil
	case codeRejected:
		// The SDK always adds the reason.
		if text := "rejected by transport"; answer.Message == text && strings.Contains(err.Error(), text+": ") {
			return nil
		}
	}
	return answer
}

// isConnectionError reports whether err indicates the MCP transport/session is
// dead (crashed subprocess, dropped socket, closed pipe) as opposed to a
// tool-level or parameter error. Used to demote a StateConnected MCP so it can
// be reconnected instead of returning transport errors forever. It goes by the
// words of the SDK and the system too, so err must not be a serverAnswer.
func isConnectionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, mcp.ErrSessionMissing) || errors.Is(err, mcp.ErrConnectionClosed) {
		return true
	}
	// Windows has numbers of its own for these, and words in the user's language.
	const wsaAborted, wsaReset, wsaRefused = 10053, 10054, 10061
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case wsaAborted, wsaReset, wsaRefused:
			return true
		}
	}
	s := strings.ToLower(err.Error())
	for _, sig := range []string{
		"eof",
		"broken pipe",
		"connection reset",
		"connection refused",
		"connection closed",
		"session closed",
		"transport closed",
		"use of closed",
		"closed network connection",
		"server closed",
		"process exited",
		"signal: killed",
		"file already closed",
	} {
		if strings.Contains(s, sig) {
			return true
		}
	}
	return false
}

// loginWatch notes whether an HTTP server asked for a login. The SDK reports a
// status by its text only, among others such as the server's address.
type loginWatch struct {
	base  http.RoundTripper
	asked atomic.Bool
}

func (w *loginWatch) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.base.RoundTrip(req)
	// Ending the session of a connect that failed is no part of the connect.
	if err == nil && !endsSession(req) && asksForLogin(resp) {
		w.asked.Store(true)
	}
	return resp, err
}

// endsSession tells whether req is the DELETE that ends a session, or a redirect
// of it, which may be a GET.
func endsSession(req *http.Request) bool {
	for req.Response != nil && req.Response.Request != nil {
		req = req.Response.Request
	}
	return req.Method == http.MethodDelete
}

var invalidToken = regexp.MustCompile(`(?i)(^|[\s,])error\s*=\s*("invalid_token"|invalid_token([\s,]|$))`)

func asksForLogin(resp *http.Response) bool {
	if resp.StatusCode == http.StatusUnauthorized {
		return true
	}
	challenge := strings.Join(resp.Header.Values("WWW-Authenticate"), ",")
	return resp.StatusCode >= 400 && invalidToken.MatchString(challenge)
}

// needsLogin reports whether a connect failed for want of a login. Some HTTP
// servers say so in their answer instead of by a status. A subprocess, without a
// watch, has no login here that could help.
func (w *loginWatch) needsLogin(err error) bool {
	if w == nil {
		return false
	}
	if w.asked.Load() {
		return true
	}
	answer := serverAnswer(err)
	if answer == nil {
		return false
	}
	message := strings.ToLower(answer.Message)
	for _, sign := range []string{"unauthorized", "authentication required", "invalid_token", "token expired"} {
		if strings.Contains(message, sign) {
			return true
		}
	}
	return false
}
