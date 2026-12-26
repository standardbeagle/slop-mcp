//go:build unix

package main

import (
	"os/signal"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStopSignals_HangupUnlessUnderNohup(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("the tests themselves run under nohup")
	}
	assert.Contains(t, stopSignals(), syscall.SIGHUP)

	signal.Ignore(syscall.SIGHUP)
	defer signal.Reset(syscall.SIGHUP)
	assert.NotContains(t, stopSignals(), syscall.SIGHUP)
	assert.Contains(t, stopSignals(), syscall.SIGTERM)
}
