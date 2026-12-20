package keenetic

import (
	"context"
	"strings"
	"testing"

	kn "github.com/BROadmin/broray/internal/keenetic"
)

// NC-1812 (5.02.C.2.0-1) renders public and down immediately on
// acknowledged creation, before the first protocol command.
type defaultsRouter struct {
	*proxyFault
	mode string
}

func (r *defaultsRouter) Parse(ctx context.Context, cmds []string) ([]kn.Result, error) {
	out, err := r.proxyFault.Parse(ctx, cmds)
	f := r.ifaces["Proxy0"]
	if f == nil || err != nil || len(out) != 1 || !out[0].OK {
		return out, err
	}
	switch cmds[0] {
	case "interface Proxy0":
		f.security = true
		f.extra = []string{"    down"}
		switch r.mode {
		case "late":
			f.security = false
			f.extra = nil
		case "public-only":
			f.extra = nil
		case "down-only":
			f.security = false
		case "duplicate":
			f.extra = append(f.extra, "    down")
		case "early-up":
			f.extra = nil
			f.up = true
		case "foreign":
			f.extra = append(f.extra, "    ip mtu 1400")
		case "reversed":
			f.security = false
			f.extra = append(f.extra, "    security-level public")
		}
	case "interface Proxy0 proxy protocol socks5":
		switch r.mode {
		case "late":
			f.security = true
			f.extra = []string{"    down"}
		case "lost-public":
			f.security = false
		case "lost-down":
			f.extra = nil
		case "early-replace":
			f.extra = nil
			f.up = true
		}
	case "interface Proxy0 up":
		f.extra = nil
	}
	return out, err
}

func TestProxy3514FirmwareDefaults(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"create", "public-only", "down-only", "duplicate", "early-up", "foreign", "reversed", "late", "lost-public", "lost-down", "early-replace", "122-protocol", "122-udp", "122-upstream", "122-connect", "122-description", "122-security", "122-up", "122-replaced"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			desc := "description \"BROray - Netherlands\""
			cmd := map[string]string{"122-protocol": "proxy protocol socks5", "122-udp": "proxy socks5-udp", "122-upstream": "proxy upstream 192.168.1.1 2080", "122-connect": "proxy connect", "122-description": desc, "122-security": "security-level public", "122-up": "up", "122-replaced": desc}[mode]
			r := &defaultsRouter{fault122(t, h, "interface Proxy0 "+cmd), mode}
			h.d.App.T = r
			if mode == "122-replaced" {
				r.hook = func() { r.ifaces["Proxy0"].extra = []string{"    ip mtu 1400", "    down"} }
			}
			err := h.s.EnsureInterface(ctx)
			cmds := r.commands()
			if !r.readAfterCreate || len(cmds) == 0 || cmds[0] != "interface Proxy0" {
				t.Fatalf("explicit creation/readback missing %v", cmds)
			}
			_, owned := h.s.loadReceipt()
			if mode == "create" {
				if err != nil || !owned || !r.ifaces["Proxy0"].up || !contains(cmds, "system configuration save") {
					t.Fatalf("fresh creation: %v %v", err, cmds)
				}
				return
			}
			if err == nil || owned || contains(cmds, "system configuration save") {
				t.Fatalf("unexpected commit %v", cmds)
			}
			if cmd != "" && (r.hits != 1 || !strings.Contains(err.Error(), "exit status 122")) {
				t.Fatalf("not one 122: %d %v", r.hits, err)
			}
			removed := contains(cmds, "no interface Proxy0")
			if cmd != "" && mode != "122-replaced" {
				if !removed || r.ifaces["Proxy0"] != nil || strings.Contains(err.Error(), "RECOVERY_REQUIRED") {
					t.Fatalf("incomplete rollback: %v %v", err, cmds)
				}
			} else if removed || r.ifaces["Proxy0"] == nil || !strings.Contains(err.Error(), "RECOVERY_REQUIRED") {
				t.Fatalf("ambiguous state changed: %v %v", err, cmds)
			}
		})
	}
}
