package keenetic

import (
	"context"
	"testing"

	kn "github.com/BROadmin/broray/internal/keenetic"
)

type deletionChange struct {
	*fakeRouter
	mode  string
	reads int
}

func (r *deletionChange) ShowText(ctx context.Context, cmd string) ([]string, error) {
	if cmd == "show running-config" {
		r.reads++
		if r.mode == "replacement" && r.reads == 2 {
			r.ifaces["Proxy0"] = &fakeIface{desc: "    description Other"}
			r.startup = r.render()
		}
	}
	return r.fakeRouter.ShowText(ctx, cmd)
}

func (r *deletionChange) Parse(ctx context.Context, cmds []string) ([]kn.Result, error) {
	if len(cmds) == 1 && cmds[0] == "system configuration save" && r.mode == "lost-save" {
		r.cmds = append(r.cmds, cmds[0])
		return []kn.Result{{OK: true, Command: cmds[0]}}, nil
	}
	out, err := r.fakeRouter.Parse(ctx, cmds)
	if len(cmds) == 1 && cmds[0] == "no interface Proxy0" && r.mode == "startup-replaced" {
		r.startup = append(r.render(), "interface Proxy0", "    description Other", "!")
	}
	return out, err
}

func TestProxy3514DeleteOwnership(t *testing.T) {
	ctx := context.Background()
	for _, entry := range []string{"manual", "uninstall"} {
		for _, mode := range []string{"normal", "replacement", "pending", "startup-replaced", "lost-save"} {
			t.Run(entry+"/"+mode, func(t *testing.T) {
				h := newHarness(t)
				if err := h.s.EnsureInterface(ctx); err != nil {
					t.Fatal(err)
				}
				h.r.resetCommands()
				r := &deletionChange{fakeRouter: h.r, mode: mode}
				if mode == "pending" {
					r.routes = append(r.routes, "ip route 192.0.2.0 255.255.255.0 Bridge0")
				}
				h.d.App.T = r
				var err error
				if entry == "manual" {
					_, err = h.s.deleteOwned(ctx)
				} else {
					err = h.s.uninstallInterface(ctx)
				}
				cmds := r.commands()
				if mode == "normal" {
					if err != nil || len(cmds) != 2 || cmds[0] != "no interface Proxy0" || cmds[1] != "system configuration save" || !nameAbsent(r.render(), "Proxy0") || !nameAbsent(r.startup, "Proxy0") {
						t.Fatal("normal deletion failed")
					}
					return
				}
				if err == nil {
					t.Error("unverified deletion reported success")
				}
				switch mode {
				case "pending", "replacement":
					if len(cmds) != 0 || r.ifaces["Proxy0"] == nil {
						t.Error("mutated after ownership or configuration changed")
					}
					if mode == "replacement" && (r.ifaces["Proxy0"] == nil || r.ifaces["Proxy0"].desc != "    description Other") {
						t.Error("replaced interface lost")
					}
				case "startup-replaced":
					if contains(cmds, "system configuration save") || !contains(r.startup, "    description Other") {
						t.Error("overwrote changed startup interface")
					}
				case "lost-save":
					if len(cmds) != 2 || nameAbsent(r.startup, "Proxy0") {
						t.Error("unexpected retry or fixture state")
					}
				}
			})
		}
	}
}

func TestProxy3514UninstallPendingDelete(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.s.EnsureInterface(ctx); err != nil {
		t.Fatal(err)
	}
	// An interrupted save can leave the owned interface only in startup.
	delete(h.r.ifaces, "Proxy0")
	h.r.resetCommands()
	if err := h.s.uninstallInterface(ctx); err == nil {
		t.Error("uninstall discarded pending persisted interface")
	}
	if len(h.r.commands()) != 0 {
		t.Error("retried a mutation without authority")
	}
}

func TestProxy3514DeleteDelayedReadback(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "stale"
		if fail {
			name = "unavailable"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			if err := h.s.EnsureInterface(ctx); err != nil {
				t.Fatal(err)
			}
			h.r.resetCommands()
			r := &delayedSavedConfig{fakeRouter: h.r, beforeSave: append([]string(nil), h.r.startup...), fail: fail}
			h.d.App.T = r
			if _, err := h.s.deleteOwned(ctx); err != nil {
				t.Fatal(err)
			}
			if !r.saved || r.reads != 2 || len(r.commands()) != 2 {
				t.Fatal("must poll reads without repeating delete or save")
			}
		})
	}
}
