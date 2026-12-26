package freeport

import (
	"net"
	"slices"
	"testing"
)

// Blocks of this test's own, between Daemon's and Stack's, so that it never probes a port another package's tests
// were just handed.
const testBlock, otherTestBlock = 16000, 18000

func TestTake(t *testing.T) {
	for _, first := range []int{testBlock, otherTestBlock} {
		ports := take(t, first, blockSize, 1990, 20)
		seen := map[int]bool{}
		for _, port := range ports {
			if port < first || port >= first+blockSize || seen[port] {
				t.Fatalf("take(%d, 20) = %v: want 20 distinct ports in %d-%d", first, ports, first, first+blockSize-1)
			}
			seen[port] = true
		}
	}
}

func TestTakeSkipsAPortInUse(t *testing.T) {
	l, err := net.Listen("tcp", addr(testBlock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	if got := take(t, testBlock, 2, 0, 1); !slices.Equal(got, []int{testBlock + 1}) {
		t.Errorf("take with %d in use = %v, want [%d]", testBlock, got, testBlock+1)
	}
}

func TestBlocksStayApart(t *testing.T) {
	blocks := []int{int(Processor), int(Daemon), testBlock, otherTestBlock, int(Stack), int(CLI), int(Commands)}
	if !slices.IsSorted(blocks) {
		t.Fatalf("blocks %v are not in order", blocks)
	}
	for i := 1; i < len(blocks); i++ {
		if blocks[i-1]+blockSize > blocks[i] {
			t.Errorf("block %d overlaps block %d", blocks[i-1], blocks[i])
		}
	}
	// Above the collector's own ports, below the ephemeral ranges.
	if blocks[0] <= 8888 || blocks[len(blocks)-1]+blockSize > 32768 {
		t.Errorf("blocks %v leave 8889-32767", blocks)
	}
}
