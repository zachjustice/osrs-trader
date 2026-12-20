package harness

import (
	"math/rand/v2"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
)

const firstPort = 10000

var (
	ports    = rand.Perm(32768 - firstPort)
	nextPort atomic.Uint32
)

// ListenBelowEphemeral chooses a port for a child process. Between the
// listener closing and the child binding, a concurrent dial or :0 listener
// could take a port in the ephemeral range (Linux from 32768, macOS from
// 49152). Walk one shuffled pool so parallel tests and Caddy don't hand
// each other the same port during that gap either.
func ListenBelowEphemeral(host string) (net.Listener, error) {
	var err error
	for range 50 {
		i := (nextPort.Add(1) - 1) % uint32(len(ports))
		addr := net.JoinHostPort(host, strconv.Itoa(firstPort+ports[i]))
		var ln net.Listener
		if ln, err = net.Listen("tcp", addr); err == nil {
			return ln, nil
		}
	}
	return nil, err
}

// FreeLoopbackAddr returns a free host:port for flip web. An unrelated
// process can still explicitly bind that port before the child starts.
func FreeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := ListenBelowEphemeral("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}
