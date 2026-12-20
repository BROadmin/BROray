package ops

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanup3514Preview(t *testing.T) {
	a := testArea(t)
	tmp := filepath.Join(a.d.Root.Dir, "tmp")
	sparse := filepath.Join(tmp, "broray-sparse")
	linked := filepath.Join(tmp, "broray-linked")
	writeFile(t, sparse, []byte("data"), 48*time.Hour)
	writeFile(t, linked, []byte("retain"), 48*time.Hour)
	if err := os.Truncate(sparse, 4<<20); err != nil {
		t.Fatal(err)
	}
	past := a.now().Add(-48 * time.Hour)
	if err := os.Chtimes(sparse, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(linked, filepath.Join(tmp, "protected")); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Stat(sparse, &st); err != nil {
		t.Fatal(err)
	}
	r := call(t, "POST", "/api/broray/cleanup-plan.cgi", cleanupTempOnly, brorayHdr)
	if r.Code != 200 || data(r)["candidateCount"] != float64(2) || data(r)["estimatedAvailableBytes"] != float64(st.Blocks)*512 {
		t.Fatalf("expected %d, preview %s", int64(st.Blocks)*512, r.Raw)
	}
}

func TestCleanup3514BlockAccounting(t *testing.T) {
	e := cleanupBlocks{device: 1, shared: map[uint64]cleanupLinks{}}
	st := unix.Stat_t{Dev: 1, Ino: 10, Nlink: 2, Blocks: 8, Mode: unix.S_IFREG}
	e.add(st)
	if e.bytes != 0 {
		t.Fatal("surviving hardlink counted")
	}
	e.add(st)
	if e.bytes != 4096 {
		t.Fatal("last link not counted once")
	}
	st.Dev = 2
	e.add(st)
	if e.invalid || e.bytes != 4096 {
		t.Fatal("other volume counted")
	}
	st.Dev = 1
	e.add(st)
	if !e.invalid {
		t.Fatal("inconsistent links accepted")
	}
}
