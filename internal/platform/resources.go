package platform

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"syscall"
)

type Capacity struct {
	TotalBytes     uint64 `json:"totalBytes"`
	AvailableBytes uint64 `json:"availableBytes"`
}

func FilesystemCapacity(path string) (Capacity, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return Capacity{}, err
	}
	size := uint64(fs.Bsize)
	return Capacity{TotalBytes: uint64(fs.Blocks) * size, AvailableBytes: uint64(fs.Bavail) * size}, nil
}

// LinuxMemory reads the memory available to userspace, including reclaimable
// memory. A zero total indicates that the kernel did not provide MemTotal.
func LinuxMemory() (Capacity, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return Capacity{}, err
	}
	if len(data) > 1<<20 {
		return Capacity{}, errors.New("invalid Linux memory information")
	}
	var result Capacity
	foundAvailable := false
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		fields := bytes.Fields(line)
		if len(fields) != 3 || string(fields[2]) != "kB" {
			continue
		}
		switch string(fields[0]) {
		case "MemTotal:", "MemAvailable:":
			value, err := strconv.ParseUint(string(fields[1]), 10, 54)
			if err != nil {
				return Capacity{}, err
			}
			if string(fields[0]) == "MemTotal:" {
				result.TotalBytes = value << 10
			} else {
				result.AvailableBytes = value << 10
				foundAvailable = true
			}
		}
	}
	if !foundAvailable {
		return Capacity{}, errors.New("MemAvailable is not reported")
	}
	return result, nil
}
