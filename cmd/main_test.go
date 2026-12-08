package main

import (
	"strings"
	"testing"
)

func TestProgressLineETA(t *testing.T) {
	// 3 MiB left at 1 MiB/s -> 3s; 0.5 MiB left at 1 MiB/s -> 1s (rounded), not 0s
	if got := progressLine(5<<20, 8<<20, 1<<20, 1<<20); !strings.HasSuffix(got, "ETA 3s") {
		t.Errorf("got %q", got)
	}
	if got := progressLine(8<<20-1<<19, 8<<20, 1<<20, 1<<20); !strings.HasSuffix(got, "ETA 1s") {
		t.Errorf("got %q", got)
	}
}
