// Package freeport hands tests loopback TCP ports for the programs they start to listen on.
//
// A port picked by binding port 0 comes from the ephemeral range (Linux 32768-60999, macOS and Windows 49152-65535),
// which the OS also hands to every other bind to port 0 and every outgoing connection, those of the test binaries go
// test runs alongside included, so it can be taken before the program binds it. The blocks here sit below those
// ranges and above the collector's own ports (4317, 4318, 8888), one per package, so packages tested at once never
// hand out the same port. Ports from two calls may repeat: a test takes all the ports it needs before any is bound in
// one call.
package freeport

import (
	"math/rand/v2"
	"net"
	"strconv"
	"testing"
)

// Block is the first port of a package's block of blockSize ports.
type Block int

const (
	Processor Block = 12000 // internal/processor/ember
	Daemon    Block = 14000 // internal/daemon
	Stack     Block = 20000 // internal/stack
	CLI       Block = 22000 // internal/cli
	Commands  Block = 24000 // e2e/commands

	blockSize = 2000
)

// Take returns n distinct ports of block that nothing listens on now. It walks the block from a random start, so that
// two runs of one package's tests at once rarely meet.
func Take(t testing.TB, block Block, n int) []int {
	t.Helper()
	return take(t, int(block), blockSize, rand.IntN(blockSize), n)
}

// Addrs is Take as 127.0.0.1:<port> addresses.
func Addrs(t testing.TB, block Block, n int) []string {
	t.Helper()
	addrs := make([]string, 0, n)
	for _, port := range Take(t, block, n) {
		addrs = append(addrs, addr(port))
	}
	return addrs
}

func take(t testing.TB, first, size, start, n int) []int {
	t.Helper()
	ports := make([]int, 0, n)
	for i := 0; i < size && len(ports) < n; i++ {
		port := first + (start+i)%size
		if l, err := net.Listen("tcp", addr(port)); err == nil {
			_ = l.Close()
			ports = append(ports, port)
		}
	}
	if len(ports) < n {
		t.Fatalf("no %d free ports in %d-%d", n, first, first+size-1)
	}
	return ports
}

func addr(port int) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}
