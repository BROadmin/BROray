package servers

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
)

func TestInterfaceModeDescriptionMatrix(t *testing.T) {
	e := newEnv(t)
	a := e.addServer(t, "trojan://pw@a.example:443#A")
	b := e.addServer(t, "trojan://pw@b.example:443#B")
	for _, tt := range []struct {
		reserve, auto bool
		description   string
	}{
		{false, false, ""},
		{false, true, "BROray - auto"},
		{true, false, "BROray - mix"},
		{true, true, "BROray - mix-auto"},
	} {
		writeReserveAutomatic(t, e, a, b, tt.reserve)
		if err := compat.WriteJSON(autoSwitchFile(e.d), map[string]any{"enabled": tt.auto}); err != nil {
			t.Fatal(err)
		}
		got, err := e.d.Svc.InterfaceDescription()
		if got != tt.description || err != nil {
			t.Errorf("reserve=%t auto=%t: got %q (%v), want %q", tt.reserve, tt.auto, got, err, tt.description)
		}
	}
}

func TestInterfaceModeTracksAutoSettingEndpoints(t *testing.T) {
	e := newEnv(t)
	a := e.addServer(t, "trojan://pw@a.example:443#A")
	b := e.addServer(t, "trojan://pw@b.example:443#B")
	if err := setActiveID(e.d, a); err != nil {
		t.Fatal(err)
	}
	e.s.seedAutoSwitch()
	var labels []string
	e.d.Svc.KeeneticSyncOwnedDescription = func(ctx context.Context) error {
		if !compat.FenceHeld(ctx) || !e.d.Lock.Busy() {
			t.Fatal("interface metadata update was not fenced")
		}
		label, err := e.d.Svc.InterfaceDescription()
		labels = append(labels, label)
		return err
	}
	toggle := func(enabled bool) {
		t.Helper()
		cfg, _ := readObjectFile(autoSwitchFile(e.d))
		body, _ := json.Marshal(map[string]any{"enabled": enabled, "expectedRevision": autoSwitchRevision(cfg)})
		if out := call(t, "POST", "/api/servers/auto-switch-enabled.cgi", string(body), nil); out.Code != 200 {
			t.Fatal(out.Raw)
		}
	}
	toggle(true)
	toggle(false)
	writeReserveAutomatic(t, e, a, b, true)
	toggle(true)
	cfg, _ := readObjectFile(autoSwitchFile(e.d))
	cfg["enabled"] = false
	body, _ := json.Marshal(cfg)
	if out := call(t, "POST", "/api/servers/auto-switch-save.cgi", string(body), nil); out.Code != 200 {
		t.Fatal(out.Raw)
	}
	if !reflect.DeepEqual(labels, []string{"BROray - auto", "", "BROray - mix-auto", "BROray - mix"}) {
		t.Fatalf("unexpected metadata updates: %v", labels)
	}
	if len(e.applied) != 0 || e.ensured.Load() != 0 || ActiveID(e.d) != a {
		t.Fatal("changing the automatic-selection setting changed the current connection")
	}
}

func TestInterfaceModeRecognizesRecordedLegacyReserveLabel(t *testing.T) {
	e := newEnv(t)
	a := e.addServer(t, "trojan://pw@a.example:443#A")
	b := e.addServer(t, "trojan://pw@b.example:443#B")
	writeReserveAutomatic(t, e, a, b, true)
	if err := compat.WriteJSON(e.d.Path("config", "interface.json"), map[string]any{"description": "BROray - mix-auto"}); err != nil {
		t.Fatal(err)
	}
	if got, err := e.s.recordedReserveInterfaceDescription(); got != "BROray - mix-auto" || err != nil {
		t.Fatalf("recorded label: %q, %v", got, err)
	}
	if got, err := e.d.Svc.InterfaceDescription(); got != "BROray - mix" || err != nil {
		t.Fatalf("desired label: %q, %v", got, err)
	}
}

func TestInterfaceModeTracksRestoredAutoSetting(t *testing.T) {
	e := newEnv(t)
	a := e.addServer(t, "trojan://pw@a.example:443#A")
	if err := setActiveID(e.d, a); err != nil {
		t.Fatal(err)
	}
	e.s.seedAutoSwitch()
	before := e.s.backupBefore()
	if err := compat.WriteJSON(autoSwitchFile(e.d), map[string]any{"enabled": true}); err != nil {
		t.Fatal(err)
	}
	var label string
	e.d.Svc.KeeneticSyncOwnedDescription = func(ctx context.Context) error {
		if !compat.FenceHeld(ctx) || !e.d.Lock.Busy() {
			t.Fatal("backup interface update was not fenced")
		}
		var err error
		label, err = e.d.Svc.InterfaceDescription()
		return err
	}
	release, ok := e.d.Lock.TryAcquire("system", "system:backup-import", "")
	if !ok {
		t.Fatal("backup fence unavailable")
	}
	defer release()
	e.s.backupAfter(compat.WithFence(e.d.Ctx), before)
	if label != "BROray - auto" || ActiveID(e.d) != a || len(e.applied) != 0 || e.ensured.Load() != 0 {
		t.Fatal("backup did not update only the interface label")
	}
}
