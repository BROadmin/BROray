package reserve

import (
	"errors"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/BROadmin/broray/internal/platform"
)

var ErrProbeWorkspaceUnconfirmed = errors.New("RESERVE_PROBE_CLEANUP_UNCONFIRMED")

// A leftover workspace may still contain a live child. Neither its age nor a
// recorded PID authorizes deletion or recovery. Stop before other mutations.
func CheckProbeWorkspaces(root platform.Root) error {
	dir, err := platform.OpenDirNoFollow(root.Tmp())
	if err != nil {
		return err
	}
	defer dir.Close()
	boot := probeBootID()
	for {
		names, err := dir.Readdirnames(128)
		for _, name := range names {
			if strings.HasPrefix(name, probePrefix) && !previousBootProbe(dir, name, boot) {
				return ErrProbeWorkspaceUnconfirmed
			}
		}
		if err == io.EOF {
			visible, e := platform.OpenDirNoFollow(root.Tmp())
			if e != nil {
				return e
			}
			defer visible.Close()
			a, ea := dir.Stat()
			b, eb := visible.Stat()
			if ea != nil || eb != nil || !os.SameFile(a, b) {
				return ErrProbeWorkspaceUnconfirmed
			}
			return nil
		}
		if err != nil {
			return err
		}
	}
}

const probePrefix = "reserve-probe-"

var probeBootPattern = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")
var probeSuffixPattern = regexp.MustCompile("^[0-9a-f]{32}$")

func probeBootID() string {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	boot := strings.TrimSpace(string(raw))
	if err != nil || !probeBootPattern.MatchString(boot) {
		return ""
	}
	return boot
}

func CreateProbeWorkspace(parent *os.File) (string, error) {
	prefix := probePrefix
	if boot := probeBootID(); boot != "" {
		prefix += boot + "."
	}
	return platform.MkdirTempAtNoFollow(parent, prefix, 0700)
}

// Never remove entries here. Only the exact private layout from another
// kernel boot excludes a surviving process. Unmarked legacy names still block.
func previousBootProbe(dir *os.File, name, boot string) bool {
	old, nonce, ok := strings.Cut(strings.TrimPrefix(name, probePrefix), ".")
	if boot == "" || !ok || old == boot || !probeBootPattern.MatchString(old) || !probeSuffixPattern.MatchString(nonce) {
		return false
	}
	held, err := platform.OpenDirAtNoFollow(dir, name)
	if err != nil {
		return false
	}
	info, err := held.Stat()
	return held.Close() == nil && err == nil && info.IsDir() && info.Mode().Perm() == 0700
}
