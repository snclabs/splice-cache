//go:build !linux

package api

import (
	"context"
	"errors"
	"net"
)

// The readiness-driven I/O threads are implemented for Linux. Elsewhere the
// RESP listener serves each connection from its own goroutine, with the same
// commands and the same replies.
const eventLoopSupported = false

type evServer struct{}

func startEventLoops(*Server, net.Listener, int, int) (*evServer, error) {
	return nil, errors.New("event loop not available on this platform")
}

func (*evServer) stop(context.Context) {}

func (*evServer) peakPendingOut() int64 { return 0 }
