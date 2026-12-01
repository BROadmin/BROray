package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestR3511AtomicDirectorySyncErrorFollowsRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "automation.json")
	fault := errors.New("fixture: directory fsync refused")
	err := writeFileAtomic(path, []byte("complete"), 0o600, func(dir string) error {
		b, err := os.ReadFile(path)
		if dir != filepath.Dir(path) || err != nil || string(b) != "complete" {
			t.Fatalf("new contents must already be readable: %q, %v", b, err)
		}
		return fault
	})
	var uncertain *AtomicDirectorySyncError
	if !errors.As(err, &uncertain) || !errors.Is(err, fault) {
		t.Fatalf("post-rename error: %v", err)
	}
	err = writeFileAtomic(filepath.Join(path, "missing-parent"), []byte("other"), 0o600, func(string) error {
		t.Fatal("pre-rename failure must not sync the directory")
		return nil
	})
	if err == nil || errors.As(err, &uncertain) {
		t.Fatalf("pre-rename error: %v", err)
	}
}
