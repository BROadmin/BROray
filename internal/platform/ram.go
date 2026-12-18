package platform

import (
	"bufio"
	"errors"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const RAMReserve = int64(32 << 20)

func ExecutableRAM(path string) (int64, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.IsDir() {
		return 0, errors.New("invalid temporary directory")
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return 0, err
	}
	if fs.Flags&(unix.ST_NOEXEC|unix.ST_RDONLY) != 0 {
		return 0, errors.New("temporary filesystem cannot run installers")
	}
	return RAMAvailable(path)
}

// RAMAvailable measures both the actual filesystem limit and currently
// available memory. /tmp is not assumed to be a RAM filesystem by its name.
func RAMAvailable(path string) (int64, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return 0, err
	}
	if uint32(fs.Type) != uint32(unix.TMPFS_MAGIC) && uint32(fs.Type) != uint32(unix.RAMFS_MAGIC) {
		return 0, errors.New("RAM_FILESYSTEM_REQUIRED")
	}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var available, free int64
	var hasAvailable bool
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		n, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || n < 0 || n > 1<<50 {
			continue
		}
		switch fields[0] {
		case "MemAvailable:":
			available, hasAvailable = n*1024, true
		case "MemFree:":
			free = n * 1024
		}
	}
	if err := scan.Err(); err != nil {
		return 0, err
	}
	// Old kernels without MemAvailable: use free pages only, not an optimistic
	// cache estimate that could include unreclaimable tmpfs pages.
	if !hasAvailable {
		available = free
	}
	if fs.Type == unix.TMPFS_MAGIC {
		limit := uint64(fs.Bavail) * uint64(fs.Bsize)
		if limit < uint64(available) {
			available = int64(limit)
		}
	}
	return available, nil
}
