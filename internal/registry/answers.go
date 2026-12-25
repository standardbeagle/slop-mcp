package registry

import (
	"errors"
	"io"
	"net"
	"strings"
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
		// Its own have nothing behind the text, or a colon and the reason.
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
