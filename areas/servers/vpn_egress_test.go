package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"time"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/xraywire"
	"github.com/BROadmin/broray/modules/reserve"
)

func expectVPNDevice(t *testing.T, data []byte, want string) {
	t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	rows, ok := cfg["outbounds"].([]any)
	if !ok {
		t.Fatal("outbounds missing")
	}
	checked := 0
	for _, row := range rows {
		switch get(row, "protocol") {
		case "blackhole", "freedom", "dns":
			continue
		}
		checked++
		if got := get(row, "streamSettings", "sockopt", "interface"); got != want {
			t.Fatalf("outbound has %v; want %s", got, want)
		}
	}
	if checked == 0 {
		t.Fatal("no VPN paths")
	}
}
func verifyVPNCore(t *testing.T, cfg []byte) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "egress.json")
	if err := os.WriteFile(p, cfg, 0600); err != nil {
		t.Fatal(err)
	}
	projected, err := xraywire.Project(cfg)
	if err != nil {
		t.Fatal(err)
	}
	expectVPNDevice(t, projected, "eth2.5")
	cmd := exec.Command(os.Getenv("BRORAY_XRAY_BIN"), "run", "-test", "-c", p)
	if err := xraywire.Adapt(cmd, p); err != nil {
		t.Fatal(err)
	}
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, msg)
	}
}

func TestVPNEgressXHTTP(t *testing.T) {
	e := newEnv(t)
	e.d.Svc.KeeneticVPNEgress = func(context.Context) (string, error) { return "eth2.5", nil }
	id := e.addServer(t, "vless://11111111-2222-4333-8444-555555555555@node.example:443?security=tls&type=xhttp&path=%2Fa#A")
	rec, err := ReadRecord(e.d, id)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := GenerateConfig(context.Background(), e.d, rec)
	if err != nil {
		t.Fatal(err)
	}
	expectVPNDevice(t, cfg, "eth2.5")
	verifyVPNCore(t, cfg)
	diag, err := reserveIsolatedConfig(cfg, netip.MustParseAddrPort("127.0.0.1:31001"), netip.MustParseAddrPort("127.0.0.1:31002"))
	if err != nil {
		t.Fatal(err)
	}
	expectVPNDevice(t, diag, "eth2.5")
	verifyVPNCore(t, diag)
}
func TestVPNEgressCopy(t *testing.T) {
	old := map[string]any{"tcpFastOpen": true}
	down := map[string]any{"sockopt": old}
	extra := map[string]any{"downloadSettings": down}
	st := map[string]any{"sockopt": old, "xhttpSettings": map[string]any{"extra": extra}}
	out := map[string]any{"protocol": "vless", "streamSettings": st}
	if err := bindVPNOutbound(out, "eth2.5"); err != nil {
		t.Fatal(err)
	}
	if old["interface"] != nil || get(st, "xhttpSettings", "extra", "downloadSettings", "sockopt", "interface") != nil {
		t.Fatal("record changed")
	}
	if get(out, "streamSettings", "sockopt", "tcpFastOpen") != true || get(out, "streamSettings", "xhttpSettings", "extra", "downloadSettings", "sockopt", "interface") != "eth2.5" {
		t.Fatal("lost socket options or split download binding")
	}
	if err := bindVPNOutbound(out, "qmi_br0"); err == nil {
		t.Fatal("conflicting bind silently changed")
	}
	for _, p := range []string{"freedom", "blackhole", "dns"} {
		o := map[string]any{"protocol": p, "streamSettings": map[string]any{"sockopt": map[string]any{"interface": "qmi_br0"}}}
		before, _ := json.Marshal(o)
		err := bindVPNOutbound(o, "eth2.5")
		after, _ := json.Marshal(o)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("modified %s", p)
		}
	}
}
func TestVPNEgressBalanced(t *testing.T) {
	e := newEnv(t)
	e.d.Svc.KeeneticVPNEgress = func(context.Context) (string, error) { return "eth2.5", nil }
	id := e.addServer(t, balancedAutomationLink(t, 11081))
	rec, err := ReadRecord(e.d, id)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := GenerateConfig(context.Background(), e.d, rec)
	if err != nil {
		t.Fatal(err)
	}
	expectVPNDevice(t, cfg, "eth2.5")
	verifyVPNCore(t, cfg)
}

func TestVPNEgressReserve(t *testing.T) {
	f := newReserveRuntimeFixture(t)
	s := f.e.s
	f.e.d.Svc.KeeneticVPNEgress = func(context.Context) (string, error) { return "eth2.5", nil }
	preview, err := s.PreviewActiveConfig(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.prepareReserveRuntime(f.ctx, f.plan.node.ID, f.plan.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(preview, plan.config) || plan.node.Fingerprint == f.plan.node.Fingerprint {
		t.Fatal("stale proof or inconsistent preview")
	}
	if ep, ok := reserve.DiagnosticEndpoint(preview); !ok || ep != f.plan.endpoint {
		t.Fatal("diagnostic endpoint changed")
	}
	expectVPNDevice(t, preview, "eth2.5")
	verifyVPNCore(t, preview)
	backup, err := s.prepareReserveRuntime(f.ctx, f.backup, f.plan.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	expectVPNDevice(t, backup.config, "eth2.5")
	f.e.d.Svc.KeeneticVPNEgress = func(context.Context) (string, error) { return "", errors.New("offline") }
	if _, err := s.prepareReserveRuntime(f.ctx, f.backup, f.plan.endpoint); err == nil {
		t.Fatal("unbound fallback")
	}
	disk, err := os.ReadFile(f.e.d.Root.XrayConfig())
	if err != nil || !bytes.Equal(disk, f.plan.config) {
		t.Fatal("preview modified active state")
	}
}

// Exercise the previous disk image and a real process replacement in the
// disposable guest. Preview alone must never attest an old process.
func TestVPNEgressMigration(t *testing.T) {
	f := newReserveRuntimeFixture(t)
	d, s := f.e.d, f.e.s
	before, err := os.ReadFile(reservePreferencesFile(d))
	if err != nil {
		t.Fatal(err)
	}
	prevID := ActiveID(d)
	d.Svc.KeeneticVPNEgress = func(context.Context) (string, error) { return "eth2.5", nil }
	next, err := s.PreviewActiveConfig(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := s.prepareReserveRuntime(f.ctx, prevID, f.plan.endpoint)
	if err != nil || !bytes.Equal(next, candidate.config) {
		t.Fatal("preview not reusable", err)
	}
	if _, err := s.bindReserveRuntime(f.ctx, candidate, nil); err == nil {
		t.Fatal("old process accepted for new WAN")
	}
	if err := platform.WriteFileAtomic(d.Root.XrayConfig(), next, 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.process.Restart(f.ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	var bound reserveActiveBinding
	for {
		bound, err = s.bindReserveRuntime(f.ctx, candidate, nil)
		if err == nil || f.process.RuntimeSnapshot().ExitConfirmed || time.Now().After(deadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil || bound.identity == f.binding.identity || bound.snapshot.Generation == f.binding.snapshot.Generation {
		t.Fatal("new runtime lacks fresh proof", err)
	}
	if _, err := s.bindReserveRuntime(f.ctx, f.plan, nil); err == nil {
		t.Fatal("retired plan accepted")
	}
	after, err := os.ReadFile(reservePreferencesFile(d))
	if err != nil || !bytes.Equal(before, after) || ActiveID(d) != prevID || bound.plan.endpoint != f.plan.endpoint {
		t.Fatal("reserve metadata or diagnostics changed")
	}
}
