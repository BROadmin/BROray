package xray

import (
	"bytes"
	"context"
	"github.com/BROadmin/broray/internal/compat"
	mxray "github.com/BROadmin/broray/modules/xray"
	"os"
	"strings"
	"testing"
)

func TestFleetUpgradeMux(t *testing.T) {
	h := newHarness(t, true)
	cfg := []byte(`{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":443,"users":[{"id":"01234567-89ab-cdef-0123-456789abcdef","encryption":"none"}]}]},"mux":{"enabled":true,"concurrency":4,"xudpConcurrency":2,"xudpProxyUDP443":"reject"}}]}`)
	path := h.d.Root.XrayConfig()
	if err := os.WriteFile(path, cfg, 0600); err != nil {
		t.Fatal(err)
	}
	ctx := compat.WithFence(context.Background())
	for _, bin := range []string{os.Getenv("BRORAY_XRAY_BIN"), "/xray"} {
		out, ok := h.s.runTest(ctx, bin, path)
		if !ok || strings.Contains(out, "is ignored") {
			t.Fatal(out)
		}
	}
	data, err := os.ReadFile("/xray")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(h.d.Root.XrayBinary(), data, 0755); err != nil {
		t.Fatal(err)
	}
	if err = h.s.ValidateConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got, e := os.ReadFile(path); e != nil || !bytes.Equal(got, cfg) || h.d.App.Xray.Running() {
		t.Fatal("validation mutated state")
	}
}

func TestFleetIncident(t *testing.T) {
	for _, c := range [][3]string{
		{"xray-error", "REALITY: received real certificate (potential MITM or redirection)", "reality-certificate"},
		{"xray-stdout", "protocol error: received DATA after END_STREAM", "http2-after-end-stream"},
		{"server-switch", "RESERVE_ONLINE_RECOVERY=UNCONFIRMED check=listener", "reserve-unconfirmed"},
		{"server-switch", "SERVER_AUTO_SWITCH_TEST=timeout", "timeout"},
	} {
		kind, route := interruptionKind(c[0], c[1]+" secret.invalid")
		if kind != c[2] || route != "" {
			t.Errorf("%s: %q", c[0], kind)
		}
	}
}

func TestFleetPrepareArchive(t *testing.T) {
	testFleetPrepareArchive(t, "/official.zip", "v26.12.22", 34144380)
}

func TestFleetPrepareArchive3516(t *testing.T) {
	testFleetPrepareArchive(t, "/official-3516.zip", "v26.12.31", 34406524)
}

func testFleetPrepareArchive(t *testing.T, archive, tag string, size int64) {
	t.Helper()
	if _, err := os.Stat(archive); os.IsNotExist(err) {
		t.Skip("requires official ARM64 archive for " + tag)
	}
	h := newHarness(t, true)
	cfg := []byte(`{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"localhost","port":443,"users":[{"id":"01234567-89ab-cdef-0123-456789abcdef","encryption":"none"}]}]},"mux":{"enabled":false}}]}`)
	path := h.d.Root.XrayConfig()
	if err := os.WriteFile(path, cfg, 0600); err != nil {
		t.Fatal(err)
	}
	prev, err := os.ReadFile(h.d.Root.XrayBinary())
	if err != nil {
		t.Fatal(err)
	}
	inst := &mxray.Installer{Root: h.d.Root, Tag: tag}
	candidate, version, err := h.s.prepareCore(context.Background(), inst, &mxray.Archive{Path: archive, Member: "xray", BinarySize: size}, inst.Tag, false)
	if err != nil || "v"+version != tag || candidate == "" {
		t.Fatal("stage", version, err)
	}
	if got, e := os.ReadFile(path); e != nil || !bytes.Equal(got, cfg) {
		t.Fatal("config modified")
	}
	if got, e := os.ReadFile(h.d.Root.XrayBinary()); e != nil || !bytes.Equal(got, prev) {
		t.Fatal("live core modified")
	}
}
