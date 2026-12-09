package xray

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBootLifecycleDiagnostic(t *testing.T) {
	h := newHarness(t, true)
	ctx := context.Background()
	check := func(result, reason string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(h.d.Root.State(), "xray-lifecycle.json"))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Boot struct{ Result, Reason string }
		}
		if err := json.Unmarshal(data, &got); err != nil || got.Boot.Result != result || got.Boot.Reason != reason {
			t.Fatalf("boot = %+v, want %s/%s, error %v", got.Boot, result, reason, err)
		}
	}
	h.s.bootStart(ctx)
	check("skipped", "no_active_server")

	active := h.d.Path("config", "active-server")
	if err := os.MkdirAll(filepath.Dir(active), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(active, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.d.Root.XrayConfig(), []byte("INVALID"), 0600); err != nil {
		t.Fatal(err)
	}
	h.s.bootStart(ctx)
	check("failed", "config_validation_failed")
}
