package keenetic

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	kn "github.com/BROadmin/broray/internal/keenetic"
)

// Inject one NDMS response between actual successful fake-router commands.
// The error travels through the production NDMC parser, including exit status.
type proxyFault struct {
	*fakeRouter
	fail            string
	stub            string
	hits            int
	hook            func()
	readAfterCreate bool
	created         bool
}

func (r *proxyFault) ShowText(ctx context.Context, cmd string) ([]string, error) {
	if r.created && cmd == "show running-config" {
		r.readAfterCreate = true
	}
	return r.fakeRouter.ShowText(ctx, cmd)
}

func (r *proxyFault) Parse(ctx context.Context, cmds []string) ([]kn.Result, error) {
	var out []kn.Result
	for _, c := range cmds {
		if c == r.fail {
			r.hits++
			if r.hook != nil {
				r.hook()
			}
			nd := kn.NewNDMC()
			nd.Binary = r.stub
			failure, err := nd.Parse(ctx, []string{c})
			return append(out, failure...), err
		}
		if strings.HasPrefix(c, "interface Proxy0 proxy protocol") && !r.readAfterCreate {
			r.hits++
		}
		res, err := r.fakeRouter.Parse(ctx, []string{c})
		if err != nil {
			return nil, err
		}
		if c == "interface Proxy0" {
			r.created = true
		}
		out = append(out, res...)
	}
	return out, nil
}

func fault122(t *testing.T, h *harness, cmd string) *proxyFault {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ndmc")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'Network::Interface::Base: unable to find Proxy0' >&2\necho 'Command::Base error[7405602]: argument parse error.' >&2\nexit 122\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r := &proxyFault{fakeRouter: h.r, fail: cmd, stub: bin}
	h.d.App.T = r
	return r
}

func TestProxy3514Selection(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.r.startup = append(h.r.startup, "interface Proxy0", "    description Other", "!")
	name, err := h.s.selectForAction(ctx, "192.168.1.1", 2080)
	if err != nil || name != "Proxy1" {
		t.Errorf("startup-only slot selected: %q %v", name, err)
	}
	if err := h.s.EnsureInterface(ctx); err == nil || len(h.r.commands()) != 0 {
		t.Errorf("unsaved config overwritten: %v", h.r.commands())
	}
}

func TestProxy3514Create(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"fresh", "rejected-create", "partial", "replaced", "vanished", "ambiguous", "unsaved", "rollback-refused"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			cmd := "interface Proxy0 description \"BROray - Netherlands\""
			if mode == "fresh" {
				cmd = ""
			}
			if mode == "rejected-create" {
				cmd = "interface Proxy0"
			}
			r := fault122(t, h, cmd)
			foreign := &fakeIface{desc: "    description Other", extra: []string{"    ip mtu 1400"}}
			switch mode {
			case "replaced", "rejected-create":
				r.hook = func() { r.ifaces["Proxy0"] = foreign }
			case "ambiguous":
				r.hook = func() { r.ifaces["Proxy0"].extra = []string{"    ip mtu 1400"} }
			case "vanished":
				r.hook = func() { delete(r.ifaces, "Proxy0") }
			case "unsaved":
				r.hook = func() { r.routes = append(r.routes, "ip route 192.0.2.0 255.255.255.0 Bridge0") }
			case "rollback-refused":
				r.reject["no interface Proxy0"] = true
			}
			err := h.s.EnsureInterface(ctx)
			if mode == "fresh" {
				if err != nil || r.hits != 0 || !r.readAfterCreate {
					t.Fatalf("missing create/readback %v %v", err, r.commands())
				}
				return
			}
			if err == nil || r.hits != 1 {
				t.Fatalf("expected one rejection, got %v count=%d", err, r.hits)
			}
			if _, ok := h.s.loadReceipt(); ok {
				t.Fatal("failed create received ownership")
			}
			if mode != "rejected-create" && (!strings.Contains(err.Error(), "exit status 122") || !strings.Contains(err.Error(), "7405602")) {
				t.Errorf("lost NDMS failure %v", err)
			}
			cmds := r.commands()
			if contains(cmds, "system configuration save") {
				t.Errorf("saved after pre-save rejection: %v", cmds)
			}
			switch mode {
			case "partial", "vanished":
				if r.ifaces["Proxy0"] != nil {
					t.Error("partial interface left")
				}
			case "rollback-refused":
				if !strings.Contains(err.Error(), "PROXY_RECOVERY_REQUIRED") {
					t.Errorf("rollback refusal hidden: %v", err)
				}
			case "replaced", "rejected-create", "ambiguous", "unsaved":
				if contains(cmds, "no interface Proxy0") || r.ifaces["Proxy0"] == nil {
					t.Errorf("unverified cleanup %v", cmds)
				}
			}
		})
	}
}

func TestProxy3514ReconnectRejected(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.s.EnsureInterface(ctx); err != nil {
		t.Fatal(err)
	}
	h.r.resetCommands()
	r := fault122(t, h, "interface Proxy0 proxy connect")
	op := h.d.Queue.StartOperation("", "router_operation", "keenetic:reconcile", "SYSTEM_RECOVERY", "cooperative", "")
	state, _, err := h.s.reconcileOnce(ctx, op)
	op.Finish(err)
	if err == nil || state == "success" || r.hits != 1 || len(r.commands()) != 0 {
		t.Fatalf("rejected reconnect %s %v hits=%d commands=%v", state, err, r.hits, r.commands())
	}
}

func TestProxy3514RepairForeignReplacement(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	if err := h.s.EnsureInterface(ctx); err != nil {
		t.Fatal(err)
	}
	h.r.resetCommands()
	h.setSocks("192.168.1.1", 2081)
	r := fault122(t, h, "interface Proxy0 proxy upstream 192.168.1.1 2081")
	foreign := &fakeIface{desc: "    description Other"}
	r.hook = func() { r.ifaces["Proxy0"] = foreign }
	if err := h.s.EnsureInterface(ctx); err == nil || len(r.commands()) != 0 || foreign.protocol != "" {
		t.Fatalf("unsafe repair rollback %v %v", err, r.commands())
	}
}

// Acknowledgement of "interface Proxy0" does not make it safe to configure
// until the exact declaration appears in a fresh running snapshot.
type proxyVisibility struct {
	*fakeRouter
	hidden int
	reads  int
}

func (r *proxyVisibility) ShowText(ctx context.Context, cmd string) ([]string, error) {
	if cmd == "show running-config" && r.ifaces["Proxy0"] != nil {
		r.reads++
		if r.reads <= r.hidden {
			return r.startup, nil
		}
	}
	return r.fakeRouter.ShowText(ctx, cmd)
}

func TestProxy3514Visibility(t *testing.T) {
	for _, hidden := range []int{1, 100} {
		h := newHarness(t)
		r := &proxyVisibility{fakeRouter: h.r, hidden: hidden}
		h.d.App.T = r
		result := h.call("POST", "/api/keenetic/create.cgi")
		count := 0
		for _, cmd := range r.commands() {
			if cmd == "interface Proxy0" {
				count++
			}
		}
		if count != 1 || result.Success != (hidden == 1) {
			t.Fatalf("hidden=%d cmds=%q", hidden, r.commands())
		}
		if hidden == 100 && (len(r.commands()) != 1 || r.reads > 8) {
			t.Fatalf("unconfirmed creation: reads=%d cmds=%q", r.reads, r.commands())
		}
	}
}

func TestProxy3514Exhaustion(t *testing.T) {
	h := newHarness(t)
	for i := 0; i <= 255; i++ {
		h.r.ifaces["Proxy"+strconv.Itoa(i)] = &fakeIface{}
	}
	h.r.startup = h.r.render()
	if err := h.s.EnsureInterface(context.Background()); err == nil || len(h.r.commands()) != 0 {
		t.Fatalf("occupied slots: %v %q", err, h.r.commands())
	}
}

func TestProxy3514NoBlindRollback(t *testing.T) {
	for _, mode := range []string{"sync", "legacy", "reconcile", "empty-replacement", "bare-create-error", "gone-on-repair"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			if mode != "empty-replacement" && mode != "bare-create-error" {
				if err := h.s.EnsureInterface(ctx); err != nil {
					t.Fatal(err)
				}
			}
			desc := "BROray - Germany"
			if mode == "empty-replacement" {
				desc = "BROray - Netherlands"
			}
			if mode == "legacy" {
				rec, _ := h.s.loadReceipt()
				rec.SchemaVersion = 1
				rec.Description = ""
				if err := compat.WriteJSON(h.s.receiptPath(), rec); err != nil {
					t.Fatal(err)
				}
				h.r.ifaces["Proxy0"].desc = ""
				h.r.startup = h.r.render()
			}
			h.r.resetCommands()
			cmd, _ := descriptionCommand("Proxy0", desc)
			if mode == "bare-create-error" {
				cmd = "interface Proxy0"
			}
			r := fault122(t, h, cmd)
			r.hook = func() {
				switch mode {
				case "reconcile":
				case "empty-replacement", "bare-create-error":
					r.ifaces["Proxy0"] = &fakeIface{}
				case "gone-on-repair":
					delete(r.ifaces, "Proxy0")
				default:
					r.ifaces["Proxy0"] = &fakeIface{desc: "    description Personal"}
				}
			}
			var err error
			switch mode {
			case "sync":
				err = h.s.syncDescriptionTo(ctx, desc)
			case "reconcile":
				h.setServer("de", "Germany")
				op := h.d.Queue.StartOperation("", "router_operation", "keenetic:reconcile", "SYSTEM_RECOVERY", "cooperative", "")
				_, _, err = h.s.reconcileOnce(ctx, op)
				op.Finish(err)
			case "empty-replacement", "bare-create-error":
				err = h.s.EnsureInterface(ctx)
			default:
				err = h.s.repairOwned(ctx, "Proxy0", "192.168.1.1", 2080, desc)
			}
			if err == nil || r.hits != 1 {
				t.Fatalf("expected single rejection: %v count=%d", err, r.hits)
			}
			if mode == "empty-replacement" || mode == "bare-create-error" {
				if contains(r.commands(), "no interface Proxy0") || !strings.Contains(err.Error(), "PROXY_RECOVERY_REQUIRED") {
					t.Fatalf("unsafe partial: %v %q", err, r.commands())
				}
			} else if mode != "reconcile" && len(r.commands()) != 0 {
				t.Fatalf("unexpected writes: %q", r.commands())
			}
		})
	}
}

func TestProxy3514Manual122(t *testing.T) {
	for _, action := range []string{"create", "repair"} {
		h := newHarness(t)
		dc, _ := descriptionCommand("Proxy0", "BROray - Netherlands")
		r := fault122(t, h, dc)
		result := h.call("POST", "/api/keenetic/"+action+".cgi")
		h.expectErr(result, 500, "KEENETIC_ACTION_FAILED")
		if r.hits != 1 || !strings.Contains(result.Error.Details.(string), "exit status 122") || len(r.ifaces) != 0 || h.d.Lock.Busy() {
			t.Fatalf("%s %v %v", action, result.Error, r.commands())
		}
	}
}

func TestProxy3514CommandBoundaries(t *testing.T) {
	ctx := context.Background()
	for _, cmd := range []string{"interface Proxy0", "interface Proxy0 proxy protocol socks5", "interface Proxy0 proxy socks5-udp", "interface Proxy0 proxy upstream 192.168.1.1 2080", "interface Proxy0 proxy connect", "interface Proxy0 description \"BROray - Netherlands\"", "interface Proxy0 security-level public", "interface Proxy0 up", "system configuration save"} {
		t.Run(cmd, func(t *testing.T) {
			h := newHarness(t)
			h.r.rci = map[string]string{"show/version": "{\"release\":\"5.02.C.2.0-1\",\"model\":\"NC-1812\",\"components\":[\"proxy\"]}"}
			r := fault122(t, h, cmd)
			err := h.s.EnsureInterface(ctx)
			if err == nil || !strings.Contains(err.Error(), "exit status 122") || r.hits != 1 || r.ifaces["Proxy0"] != nil || !nameAbsent(r.startup, "Proxy0") || h.s.udpUnsupported(ctx) {
				t.Fatalf("replayed, hidden or left partial state: %v count=%d %q", err, r.hits, r.commands())
			}
		})
	}
}

func TestProxy3514SlotRecovery(t *testing.T) {
	ctx := context.Background()
	t.Run("description-token", func(t *testing.T) {
		h := newHarness(t)
		h.setServer("nl", "VPN Proxy0 group")
		if err := h.s.EnsureInterface(ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("ambiguous-receipt", func(t *testing.T) {
		h := newHarness(t)
		if err := os.WriteFile(h.s.receiptPath(), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := h.s.EnsureInterface(ctx); err == nil || len(h.r.commands()) != 0 {
			t.Fatalf("invalid receipt overwritten: %v", h.r.commands())
		}
	})
	t.Run("disappeared-owned", func(t *testing.T) {
		h := newHarness(t)
		h.r.ifaces["Proxy0"] = &fakeIface{desc: "    description Personal"}
		h.r.startup = h.r.render()
		if err := h.s.EnsureInterface(ctx); err != nil {
			t.Fatal(err)
		}
		delete(h.r.ifaces, "Proxy0")
		delete(h.r.ifaces, "Proxy1")
		h.r.startup = h.r.render()
		h.r.resetCommands()
		if err := h.s.EnsureInterface(ctx); err != nil {
			t.Fatal(err)
		}
		if cmds := h.r.commands(); len(cmds) == 0 || cmds[0] != "interface Proxy1" {
			t.Fatalf("lost previous slot: %q", cmds)
		}
	})
	t.Run("occupied-old-name", func(t *testing.T) {
		h := newHarness(t)
		if err := h.s.EnsureInterface(ctx); err != nil {
			t.Fatal(err)
		}
		h.r.ifaces["Proxy0"] = &fakeIface{desc: "    description Personal"}
		h.r.startup = h.r.render()
		h.r.resetCommands()
		if err := h.s.EnsureInterface(ctx); err == nil || len(h.r.commands()) != 0 {
			t.Fatalf("conflicting receipt silently rebound: %q", h.r.commands())
		}
	})
}
