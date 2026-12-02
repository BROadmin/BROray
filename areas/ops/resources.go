package ops

import (
	"bytes"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

type resourceValue struct {
	platform.Capacity
	CheckedAt time.Time `json:"checkedAt"`
	Stale     bool      `json:"stale,omitempty"`
}

type cpuTicks struct{ total, idle uint64 }

type coreUsage struct {
	Core    int `json:"core"`
	Percent int `json:"percent"`
}

type cpuValue struct {
	Percent   int         `json:"percent"`
	Cores     []coreUsage `json:"cores"`
	CheckedAt time.Time   `json:"checkedAt"`
	Stale     bool        `json:"stale,omitempty"`
}

type homeResources struct {
	Storage          *resourceValue `json:"storage"`
	Memory           *resourceValue `json:"memory"`
	CPU              *cpuValue      `json:"cpu"`
	WAN              *wanValue      `json:"wan"`
	StorageShortfall bool           `json:"storageShortfall,omitempty"`
}

type resourceSampler struct {
	mu          sync.Mutex
	last        homeResources
	ticks       map[int]cpuTicks
	tickedAt    time.Time
	wanBaseline *wanSample
}

func readCapacity(previous *resourceValue, current platform.Capacity, err error, now time.Time) *resourceValue {
	if err == nil && current.TotalBytes > 0 && current.AvailableBytes <= current.TotalBytes {
		return &resourceValue{Capacity: current, CheckedAt: now}
	}
	if previous == nil {
		return nil
	}
	stale := *previous
	stale.Stale = true
	return &stale
}

func (a *area) homeResources() homeResources {
	c := &a.resources
	c.mu.Lock()
	defer c.mu.Unlock()
	now := a.now()
	storage, err := platform.FilesystemCapacity(a.d.Root.Dir)
	c.last.Storage = readCapacity(c.last.Storage, storage, err, now)
	memory, err := platform.LinuxMemory()
	c.last.Memory = readCapacity(c.last.Memory, memory, err, now)
	if elapsed := now.Sub(c.tickedAt); elapsed >= time.Second || elapsed < 0 {
		c.sampleCPU(now)
	}
	result := c.last
	if wan := result.WAN; wan != nil {
		age := now.Sub(wan.CheckedAt)
		if age < 0 || age > snapshotExpire*time.Second {
			result.WAN = nil
		} else if age > snapshotFresh*time.Second && !wan.Stale {
			stale := *wan
			stale.Stale = true
			result.WAN = &stale
		}
	}
	if result.Storage != nil && !result.Storage.Stale {
		chk, _, fresh := a.checkCache()
		if fresh {
			report := chk.UpdateSpace
			if report == nil {
				report = chk.ReinstallSpace
			}
			if report != nil {
				for _, fs := range report.Filesystems {
					for _, path := range fs.Paths {
						if path == a.d.Root.Dir && storage.AvailableBytes < fs.RequiredBytes {
							result.StorageShortfall = true
						}
					}
				}
			}
		}
	}
	return result
}

func (s *resourceSampler) sampleCPU(now time.Time) {
	data, err := os.ReadFile("/proc/stat")
	current := parseCPUTicks(data)
	if err == nil && now.After(s.tickedAt) {
		if percent, ok := cpuPercent(s.ticks[-1], current[-1]); ok {
			cores := make([]coreUsage, 0, len(current)-1)
			for core, ticks := range current {
				if core < 0 {
					continue
				}
				if usage, ok := cpuPercent(s.ticks[core], ticks); ok {
					cores = append(cores, coreUsage{core, usage})
				}
			}
			sort.Slice(cores, func(i, j int) bool { return cores[i].Core < cores[j].Core })
			s.last.CPU = &cpuValue{Percent: percent, Cores: cores, CheckedAt: now}
			s.ticks, s.tickedAt = current, now
			return
		}
	}
	if s.last.CPU != nil {
		stale := *s.last.CPU
		stale.Stale = true
		s.last.CPU = &stale
	}
	s.ticks, s.tickedAt = current, now
}

func parseCPUTicks(data []byte) map[int]cpuTicks {
	result := make(map[int]cpuTicks)
	if len(data) > 1<<20 {
		return result
	}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		fields := strings.Fields(string(line))
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		core := -1
		if suffix := strings.TrimPrefix(fields[0], "cpu"); suffix != "" {
			var err error
			core, err = strconv.Atoi(suffix)
			if err != nil || core < 0 {
				continue
			}
		}
		// guest and guest_nice are already included in user and nice.
		var ticks cpuTicks
		for i, field := range fields[1:min(len(fields), 9)] {
			value, err := strconv.ParseUint(field, 10, 64)
			if err != nil || value > math.MaxUint64-ticks.total {
				ticks = cpuTicks{}
				break
			}
			ticks.total += value
			if i == 3 || i == 4 {
				ticks.idle += value
			}
		}
		if ticks.total > 0 {
			result[core] = ticks
		}
	}
	return result
}

func cpuPercent(previous, current cpuTicks) (int, bool) {
	if previous.total == 0 || current.total <= previous.total || current.idle < previous.idle {
		return 0, false
	}
	total, idle := current.total-previous.total, current.idle-previous.idle
	if idle > total {
		return 0, false
	}
	return int(math.Round(100 * float64(total-idle) / float64(total))), true
}
