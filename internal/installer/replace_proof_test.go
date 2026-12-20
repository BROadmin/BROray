package installer

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/platform"
)

func TestSwapProof(t *testing.T) {
	for _, tc := range []string{"process-stale", "process-none", "process-exact", "commit-init", "cleanup-init", "cleanup-legacy"} {
		t.Run(tc, func(t *testing.T) {
			runReplacementCase(t, tc)
		})
	}
}

func testReplacementProcess(t *testing.T, tc string, root platform.Root, j *Journal) {
	t.Helper()
	lock, err := platform.TryLock(root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	ln, err := net.Listen("unix", root.DaemonSocket())
	if err != nil {
		t.Fatal(err)
	}
	var exact atomic.Bool
	exact.Store(tc == "process-exact")
	mux := http.NewServeMux()
	mux.HandleFunc(control.PingPath, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":{"version":"3.5.14"}}`))
	})
	control.MountBuildObservation(mux, func(_ context.Context, expected string) (control.BuildObservation, bool) {
		hash := j.StagedSHA256
		known := exact.Load()
		if !known && tc == "process-stale" {
			hash = j.PreviousSHA256
		}
		return control.BuildObservation{Version: j.To, Revision: "r2", SHA256: hash}, expected == j.StagedSHA256 && (known || tc != "process-none")
	})
	srv := http.Server{Handler: mux}
	go srv.Serve(ln)
	defer srv.Close()
	current := filepath.Join(root.Current(), "broray")
	o := ApplyOptions{Root: root}
	if !exact.Load() {
		for i := 0; i < 2; i++ {
			if state, err := Recover(o); err == nil || state == RecoverCommitted {
				t.Fatal("confirmed unproven process")
			}
			saved, err := LoadJournal(root)
			if err != nil || saved == nil || saved.State != JStarted {
				t.Fatal("lost recovery state")
			}
			if b, err := os.ReadFile(current + ".old"); err != nil || string(b) != "r1" {
				t.Fatal("lost previous binary")
			}
			if b, err := os.ReadFile(j.InitBackup); err != nil || string(b) != renderInitScript(root) {
				t.Fatal("lost init backup")
			}
		}
		exact.Store(true)
	}
	for _, want := range []RecoverOutcome{RecoverCommitted, RecoverNothing} {
		if state, err := Recover(o); err != nil || state != want {
			t.Fatalf("recover: got %s, %v, want %s", state, err, want)
		}
	}
	for _, p := range []string{current + ".old", j.InitBackup} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatal("unexpected recovery file", p)
		}
	}
	if b, err := os.ReadFile(current); err != nil || string(b) != "r2" {
		t.Fatal("replacement missing")
	}
}
