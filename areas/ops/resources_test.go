package ops

import (
	"errors"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

func TestR3511CPUUsesDeltasAndIgnoresGuestDoubleCount(t *testing.T) {
	first := parseCPUTicks([]byte("cpu  10 0 10 80 0 0 0 0 5 0\ncpu0 10 0 10 80 0 0 0 0 5 0\ncpu1 invalid 0 0 8\n"))
	second := parseCPUTicks([]byte("cpu  21 0 15 84 0 0 0 0 15 0\ncpu0 21 0 15 84 0 0 0 0 15 0\n"))
	for _, key := range []int{-1, 0} {
		if got, ok := cpuPercent(first[key], second[key]); !ok || got != 80 {
			t.Fatalf("core %d: %d %t", key, got, ok)
		}
	}
	if _, ok := cpuPercent(first[1], second[0]); ok {
		t.Fatal("invalid baseline authorized a reading")
	}
	if _, ok := cpuPercent(second[0], first[0]); ok {
		t.Fatal("counter reset authorized a reading")
	}
}

func TestR3511ResourceSourceFailureRetainsLastReadingAsStale(t *testing.T) {
	when := time.Now()
	available := platform.Capacity{TotalBytes: 512, AvailableBytes: 125}
	observed := readCapacity(nil, available, nil, when)
	stale := readCapacity(observed, platform.Capacity{}, errors.New("fixture unavailable"), when.Add(time.Minute))
	if stale == nil || !stale.Stale || stale.AvailableBytes != available.AvailableBytes || !stale.CheckedAt.Equal(when) || observed.Stale {
		t.Fatalf("lost confirmed reading or changed time: %+v", stale)
	}
	if readCapacity(nil, platform.Capacity{TotalBytes: 12, AvailableBytes: 13}, nil, when) != nil {
		t.Fatal("invalid capacity should yield unknown")
	}
}
