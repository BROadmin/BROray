package keenetic

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	kn "github.com/BROadmin/broray/internal/keenetic"
)

type reserveReadTrace struct {
	kn.Transport
	commands []string
}

func (t *reserveReadTrace) ShowText(ctx context.Context, command string) ([]string, error) {
	t.commands = append(t.commands, command)
	return t.Transport.(textShower).ShowText(ctx, command)
}

func TestR20LocalWitnessBetweenTwoFreshNativeSnapshots(t *testing.T) {
	for _, mode := range []string{"stable", "running-drift", "startup-drift", "link-down", "cancelled", "witness-refused"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			if err := h.s.EnsureInterface(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitIPv6(t, h.s, "unknown")
			name := h.s.ownerName(h.s.capture(context.Background()))
			release, ok := h.d.Lock.TryAcquire("test", "verify-between-native-snapshots", name)
			if !ok {
				t.Fatal("fence")
			}
			defer release()
			trace := &reserveReadTrace{Transport: h.d.App.T}
			h.d.App.T = trace
			h.r.resetCommands()
			ctx, cancel := context.WithCancel(compat.WithFence(context.Background()))
			defer cancel()
			target, err := h.s.verifyOwnedInterfaceTarget(ctx, "BROray - Netherlands", true, func(target compat.OwnedInterfaceTarget) error {
				if target.Name != name {
					t.Fatal("witness did not receive independently proven target")
				}
				trace.commands = append(trace.commands, "witness")
				switch mode {
				case "running-drift":
					h.r.ifaces[name].extra = []string{"    mtu 1400"}
				case "startup-drift":
					h.r.startup = nil
				case "link-down":
					h.r.connected = false
				case "cancelled":
					cancel()
				case "witness-refused":
					return errors.New("test process no longer owns listener")
				}
				return nil
			})
			if len(h.r.cmds) != 0 {
				t.Fatal("verification mutated router", h.r.cmds)
			}
			if mode != "stable" {
				if err == nil || target != (compat.OwnedInterfaceTarget{}) {
					t.Fatal("accepted changed/unconfirmed target", target, err)
				}
				return
			}
			want := []string{"show running-config", "more startup-config", "show interface " + name, "witness",
				"show running-config", "more startup-config", "show interface " + name}
			if err != nil || target.Name != name || !reflect.DeepEqual(trace.commands, want) {
				t.Fatalf("want two complete reads around local proof, got %+v: %v %v", target, trace.commands, err)
			}
		})
	}
}
