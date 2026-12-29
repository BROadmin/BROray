package xraywire

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// FD 3 remains the supervised child guard. Standard input contains the exact projected
// config, readable for the child's lifetime and unlinked before any write.
const runtimePath = "stdin:"

func prefix(path string, raw []byte) string {
	h := sha256.New()
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write(raw)
	return fmt.Sprintf("broray-%x-", h.Sum(nil))
}
func Attach(cmd *exec.Cmd, path string, raw []byte) (*os.File, error) {
	data, err := Project(raw)
	if err != nil || bytes.Equal(data, raw) {
		return nil, err
	}
	if len(cmd.ExtraFiles) != 1 {
		return nil, incompatible
	}
	w, err := os.CreateTemp("", prefix(path, raw))
	if err != nil {
		return nil, err
	}
	defer w.Close()
	if err = os.Remove(w.Name()); err != nil {
		return nil, err
	}
	if _, err = w.Write(data); err != nil {
		return nil, err
	}
	f, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", w.Fd()))
	if err != nil {
		return nil, err
	}
	cmd.Stdin = f
	cmd.Args = []string{cmd.Args[0], "run", "-c", runtimePath, "-format", "json"}
	return f, nil
}
func Matches(dir *os.File, cmdline []byte, bin, path string, raw []byte) bool {
	if !bytes.Equal(cmdline, []byte(bin+"\x00run\x00-c\x00"+runtimePath+"\x00-format\x00json\x00")) || !Modern(bin) {
		return false
	}
	data, err := Project(raw)
	if err != nil || bytes.Equal(data, raw) {
		return false
	}
	fd, err := unix.Openat(int(dir.Fd()), "fd/0", unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	f := os.NewFile(uintptr(fd), "config")
	defer f.Close()
	name, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil || !strings.HasPrefix(filepath.Base(name), prefix(path, raw)) {
		return false
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 0 || st.Size != int64(len(data)) {
		return false
	}
	content, err := io.ReadAll(io.LimitReader(f, int64(len(data))+1))
	return err == nil && bytes.Equal(data, content)
}
