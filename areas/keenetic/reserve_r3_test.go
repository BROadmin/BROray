package keenetic

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	kn "github.com/BROadmin/broray/internal/keenetic"
)

type rThreeReads struct {
	kn.Transport
	count  int
	failAt int
}

func (r *rThreeReads) ShowText(ctx context.Context, command string) ([]string, error) {
	r.count++
	if r.count == r.failAt {
		return nil, errors.New("private.invalid:443 auth=secret")
	}
	time.Sleep(3 * time.Millisecond)
	return r.Transport.(textShower).ShowText(ctx, command)
}
func TestR3KeeneticTimings(t *testing.T) {
	h := newHarness(t)
	if err := h.s.EnsureInterface(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitIPv6(t, h.s, "unknown")
	name := h.s.ownerName(h.s.capture(context.Background()))
	release, ok := h.d.Lock.TryAcquire("test", "native-timing", name)
	if !ok {
		t.Fatal("lock")
	}
	defer release()
	tr := &rThreeReads{Transport: h.d.App.T, failAt: 5}
	h.d.App.T = tr
	var logs bytes.Buffer
	h.d.Log = log.New(&logs, "", 0)
	ctx := compat.WithFence(context.Background())
	seen := 0
	target, err := h.s.verifyOwnedInterfaceTarget(ctx, "BROray - Netherlands", true, func(compat.OwnedInterfaceTarget) error { seen++; return nil })
	if err == nil || target.Name != "" || tr.count != 5 || seen != 1 {
		t.Fatal("invalid snapshot accepted or wrong order", tr.count, seen)
	}
	line := logs.String()
	for _, key := range []string{"RESERVE_INTERFACE_TIMING", "stage=after-startup", "result=failed", "lock_ms=", "before_running_ms=", "before_startup_ms=", "before_interface_ms=", "witness_ms=", "after_running_ms=", "after_startup_ms=", "after_interface_ms=-1", "total_ms="} {
		if !strings.Contains(line, key) {
			t.Fatalf("missing %q in safe timing line", key)
		}
	}
	for _, raw := range []string{name, "secret", "private.invalid", "Netherlands"} {
		if strings.Contains(line, raw) {
			t.Fatal("sensitive timing log")
		}
	}
}

func TestR3KeeneticDeadline(t *testing.T) {
	h := newHarness(t)
	if err := h.s.EnsureInterface(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitIPv6(t, h.s, "unknown")
	name := h.s.ownerName(h.s.capture(context.Background()))
	release, ok := h.d.Lock.TryAcquire("test", "native-deadline", name)
	if !ok {
		t.Fatal("lock")
	}
	defer release()
	var logs bytes.Buffer
	h.d.Log = log.New(&logs, "", 0)
	tr := &rThreeReads{Transport: h.d.App.T}
	h.d.App.T = tr
	h.s.mu.Lock()
	ctx, cancel := context.WithTimeout(compat.WithFence(context.Background()), 100*time.Millisecond)
	defer cancel()
	returned := make(chan error, 1)
	go func() { _, err := h.s.VerifyOwnedInterfaceTarget(ctx, "BROray - Netherlands"); returned <- err }()
	select {
	case err := <-returned:
		h.s.mu.Unlock()
		if !errors.Is(err, context.DeadlineExceeded) || tr.count != 0 || !strings.Contains(logs.String(), "stage=lock result=deadline") {
			t.Fatal("unbounded lock wait or diagnostic missing", err, tr.count)
		}
	case <-time.After(2 * time.Second):
		h.s.mu.Unlock()
		<-returned
		t.Fatal("mutex wait ignored parent deadline")
	}
	logs.Reset()
	ctx = compat.WithFence(context.Background())
	v, err := h.s.verifyOwnedInterfaceTarget(ctx, "BROray - Netherlands", true, func(compat.OwnedInterfaceTarget) error {
		time.Sleep(1050 * time.Millisecond)
		return nil
	})
	if err != nil || v.Name != name || tr.count != 6 || !strings.Contains(logs.String(), "stage=complete result=ok") || strings.Contains(logs.String(), "after_interface_ms=-1") {
		t.Fatal("slow success missing", err, tr.count)
	}
	logs.Reset()
	tr.count = 0
	_, err = h.s.verifyOwnedInterfaceTarget(ctx, "BROray - Netherlands", true, func(compat.OwnedInterfaceTarget) error { return errors.New("private.invalid:443") })
	if err == nil || tr.count != 3 || !strings.Contains(logs.String(), "stage=witness result=failed") || strings.Contains(logs.String(), "private.invalid") {
		t.Fatal("witness classification or privacy")
	}
}
