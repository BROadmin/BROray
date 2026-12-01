package servers

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestR20EnableAfterSlowNativeRename(t *testing.T) {
	for _, sample := range []struct {
		name    string
		running time.Duration
	}{
		{"artuhinoy-lower-sample", 3130 * time.Millisecond},
		{"artuhinoy-upper-sample", 6150 * time.Millisecond},
	} {
		t.Run(sample.name, func(t *testing.T) {
			f, description := reserveModeQueueFixture(t)
			e := f.e
			// The physically retained journal showed identical previous and next config
			// bytes. Let the existing ordinary session already own the diagnostic socket.
			before, err := f.process.ReplaceIfCurrent(f.ctx, f.process.RuntimeSnapshot(), func() error {
				return platform.WriteFileAtomic(e.d.Root.XrayConfig(), f.plan.config, 0600)
			})
			if err != nil {
				t.Fatal(err)
			}
			target := commitFixtureTarget(t, f)
			deadline := time.Now().Add(5 * time.Second)
			for {
				process, err := reserve.CaptureProcess(before.PID, e.d.Root.XrayBinary())
				if err == nil {
					if _, err := reserve.VerifyListener(process, target.Upstream); err == nil {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatal("fixture listener did not start")
				}
				time.Sleep(20 * time.Millisecond)
			}

			ordinary := e.d.Svc.KeeneticVerifyInterfaceTarget
			syncDescription := e.d.Svc.KeeneticSyncOwnedDescription
			renamed, runningReads := 0, 0
			e.d.Svc.KeeneticSyncOwnedDescription = func(ctx context.Context) error {
				if err := syncDescription(ctx); err != nil {
					return err
				}
				if *description == "BROray - mix-auto" {
					renamed++
				}
				return nil
			}
			snapshot := func(ctx context.Context, want string) (compat.OwnedInterfaceTarget, error) {
				if want == "BROray - mix-auto" {
					runningReads++
					// Kernel measurement of one running-config read plus observed
					// startup-config and interface reads. Nothing in this fixture mutates
					// or interferes with Xray, the journal, or the native owner.
					select {
					case <-ctx.Done():
						return compat.OwnedInterfaceTarget{}, ctx.Err()
					case <-time.After(sample.running + 100*time.Millisecond):
					}
				}
				return ordinary(ctx, want)
			}
			paired := func(ctx context.Context, want string, live bool, witness func(compat.OwnedInterfaceTarget) error) (compat.OwnedInterfaceTarget, error) {
				first, err := snapshot(ctx, want)
				if err != nil {
					return compat.OwnedInterfaceTarget{}, err
				}
				if witness != nil {
					if err := witness(first); err != nil {
						return compat.OwnedInterfaceTarget{}, err
					}
				}
				last, err := snapshot(ctx, want)
				if err != nil {
					return compat.OwnedInterfaceTarget{}, err
				}
				if first != last {
					return compat.OwnedInterfaceTarget{}, errors.New("fixture owner changed")
				}
				return last, nil
			}
			e.d.Svc.KeeneticVerifyInterfaceTarget = func(ctx context.Context, want string) (compat.OwnedInterfaceTarget, error) {
				return paired(ctx, want, true, nil)
			}
			// Use precisely the same scenario on the original release, which does not
			// have the interleaved ownership hook yet, and on the fixed source.
			field := reflect.ValueOf(e.d.Svc).Elem().FieldByName("KeeneticVerifyInterfaceBracketed")
			if field.IsValid() {
				field.Set(reflect.ValueOf(paired))
			}
			prefs, err := readReservePreferences(e.d)
			if err != nil {
				t.Fatal(err)
			}
			nonce := strings.Repeat("49", 16)
			if reply := reserveModeRequest(t, true, prefs.Revision, nonce); reply.Code != 202 {
				t.Fatal("mode was not admitted", reply.Code, reply.Raw)
			}
			runReserveQueue(t, e)
			end := time.Now().Add(42 * time.Second)
			for time.Now().Before(end) {
				row, ok := e.d.Queue.Request("q-" + nonce)
				if ok && row.State != "queued" && row.State != "running" {
					if row.State != "completed" {
						log, _ := os.ReadFile(e.s.logPath())
						t.Fatalf("mode failed after rename, code=%s renames=%d runningReads=%d\n%s", row.ErrorCode, renamed, runningReads, log)
					}
					if renamed != 1 || runningReads != 2 || *description != "BROray - mix-auto" {
						t.Fatalf("missing single rename or paired native evidence: renames=%d runningReads=%d", renamed, runningReads)
					}
					if f.process.RuntimeSnapshot() != before {
						t.Fatal("unchanged Xray configuration was restarted")
					}
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Fatal("reserve-mode never reached a terminal state")
		})
	}
}
