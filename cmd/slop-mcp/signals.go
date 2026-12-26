package main

import (
	"os"
	"os/signal"
	"syscall"
)

// stopSignals are the signals that end slop-mcp in order, so that it ends its
// MCP servers too. They run in process groups of their own, so a terminal that
// closes tells only slop-mcp. Under nohup it stays, as asked.
func stopSignals() []os.Signal {
	signals := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signals
}
