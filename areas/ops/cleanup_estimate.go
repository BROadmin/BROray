package ops

import (
	"context"
	"math"
	"path/filepath"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/geodata"
	"golang.org/x/sys/unix"
)

type cleanupLinks struct {
	selected, links uint64
	blocks          int64
}
type cleanupBlocks struct {
	device  uint64
	shared  map[uint64]cleanupLinks
	bytes   int64
	invalid bool
}

// Linux st_blocks is expressed in 512-byte units, independent of f_bsize.
// This estimates allocations, not filesystem metadata, open FDs or compression.
func (e *cleanupBlocks) add(st unix.Stat_t) {
	if e == nil || uint64(st.Dev) != e.device {
		return
	}
	blocks := int64(st.Blocks)
	links := uint64(st.Nlink)
	if links == 0 || blocks < 0 || blocks > (math.MaxInt64-e.bytes)/512 {
		e.invalid = true
		return
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR && links > 1 {
		k := uint64(st.Ino)
		v := e.shared[k]
		if v.selected > 0 && (v.links != links || v.blocks != blocks) {
			e.invalid = true
			return
		}
		v = cleanupLinks{v.selected + 1, links, blocks}
		e.shared[k] = v
		if v.selected > links {
			e.invalid = true
		}
		if v.selected != links {
			return
		}
	}
	e.bytes += blocks * 512
}

func (a *area) estimatedAvailable(ctx context.Context, lines []cleanupLine) (int64, bool) {
	dir, err := platform.OpenDirNoFollow(a.d.Root.Dir)
	if err != nil {
		return 0, false
	}
	defer dir.Close()
	var fs unix.Statfs_t
	var root unix.Stat_t
	if unix.Fstatfs(int(dir.Fd()), &fs) != nil || unix.Fstat(int(dir.Fd()), &root) != nil {
		return 0, false
	}
	// Unknown CoW/reflink allocation and sharing cannot be inferred from nlink.
	const ubifs = 0x24051905
	switch uint32(fs.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.TMPFS_MAGIC, unix.RAMFS_MAGIC, ubifs:
	default:
		return 0, false
	}
	est := cleanupBlocks{device: uint64(root.Dev), shared: map[uint64]cleanupLinks{}}
	for _, line := range lines {
		if ctx.Err() != nil {
			return 0, false
		}
		if line.kind == "retire" {
			store, err := geodata.Open(filepath.Join(a.d.Root.Runtime(), geodata.AssetDirectory))
			if err != nil {
				return 0, false
			}
			files, err := store.HistoryAssets(ctx, geodata.HistoryPlan{Identity: line.identity, Bytes: line.size})
			store.Close()
			if err != nil {
				return 0, false
			}
			for _, st := range files {
				est.add(st)
			}
			continue
		}
		h, err := a.openCleanup(line.rel)
		if err != nil {
			return 0, false
		}
		_, _, id, err := h.describeWithBlocks(&est)
		h.close()
		if err != nil || (line.kind != "consolidate" && id != line.identity) {
			return 0, false
		}
	}
	return est.bytes, !est.invalid
}
