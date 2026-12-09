package xray

import (
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/BROadmin/broray/internal/platform"
	"golang.org/x/sys/unix"
)

const profileConfigLimit = 2 << 20

func readProfileConfig(path string) ([]byte, error) {
	dir, err := platform.OpenDirNoFollow(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name := filepath.Base(path)
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > profileConfigLimit {
		return nil, errors.New("profile config unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(f, profileConfigLimit+1))
	if err != nil || int64(len(raw)) != st.Size() {
		return nil, errors.New("profile config unavailable")
	}
	return raw, nil
}

// ProfileConfig returns private bytes only when the standard supervised
// launch used the same file contents. The report must project an allowlist.
func (p *Process) ProfileConfig(expected RuntimeSnapshot) ([]byte, string, error) {
	p.mu.Lock()
	if !expected.Running || p.runtimeSnapshotLocked() != expected || p.cur.profileDigest == ([32]byte{}) {
		p.mu.Unlock()
		return nil, "", ErrRuntimeChanged
	}
	digest, selector := p.cur.profileDigest, p.cur.profileSelector
	p.mu.Unlock()
	raw, err := readProfileConfig(p.root.XrayConfig())
	if err != nil || sha256.Sum256(raw) != digest || p.RuntimeSnapshot() != expected {
		return nil, "", ErrRuntimeChanged
	}
	return raw, selector, nil
}
