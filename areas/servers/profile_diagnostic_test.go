package servers

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/platform"
)

func TestHappMuxActiveProfileDiagnostic(t *testing.T) {
	bin := os.Getenv("BRORAY_XRAY_BIN")
	if bin == "" {
		t.Skip("pinned Xray fixture required")
	}
	e := newEnv(t)
	link := "vless://00000000-0000-4000-8000-000000000001@hidden-edge.example.test:443?type=xhttp&mode=packet-up&encryption=none#SensitiveName"
	id := e.addServer(t, link)
	record, err := ReadRecord(e.d, id)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{"enabled": true, "concurrency": json.Number("0"), "xudpConcurrency": json.Number("0"), "xudpProxyUDP443": "skip"}
	record, err = ApplyClientFields(record, map[string]any{"mux": fields})
	if err != nil {
		t.Fatal(err)
	}
	set := record["xhttp"].(map[string]any)
	set["extra"] = map[string]any{"xmux": map[string]any{"maxConnections": "1-2"},
		"headers": map[string]any{"Authorization": "super-secret-diagnostic-fixture"}}
	record["source"] = map[string]any{"type": "subscription", "subscriptionId": "sub-diagnostic", "muxFields": map[string]any{"enabled": "happ-header"}}
	profile, err := Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(RecordPath(e.d, id), profile, 0600); err != nil {
		t.Fatal(err)
	}
	if err := setActiveID(e.d, id); err != nil {
		t.Fatal(err)
	}
	port := freeTCP(t)
	config, err := XrayConfig(record, GenSettings{Listen: "127.0.0.1", SocksPort: port}, "diagnostics")
	if err != nil {
		t.Fatal(err)
	}
	e.d.App = app.New(e.d.Root, platform.DefaultConfig(), e.d.Log)
	e.d.App.Xray.Binary = bin
	if err := os.WriteFile(e.d.Root.XrayConfig(), config, 0600); err != nil {
		t.Fatal(err)
	}
	p := e.d.App.Xray
	if err := p.Start(e.d.Ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop(context.Background()) })
	deadline := time.Now().Add(4 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(port), 80*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Xray did not bind the test SOCKS listener")
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.d.Svc.SubscriptionsPendingProfile = func(source, server string) map[string]any {
		if source != "sub-diagnostic" || server != id {
			t.Fatal("pending identity differs")
		}
		next, err := ApplyClientFields(record, map[string]any{"mux": map[string]any{"enabled": false}})
		if err != nil {
			t.Fatal(err)
		}
		return ProfileDiagnosticForRecord(next)
	}
	result := e.s.effectiveProfileDiagnostic(e.d.Ctx)
	if result["state"] != "observed" || result["xrayVersion"] != "26.11.9" ||
		get(result, "applied", "mux", "concurrency") != int64(0) ||
		get(result, "effectiveMux", "tcpConcurrency") != int64(128) ||
		get(result, "applied", "xmux", "maxConnections") != "1-2" || result["pendingSettingsDiffer"] != true {
		t.Fatalf("effective report misidentified the profile: %v", result)
	}
	if result["muxSources"].(map[string]string)["enabled"] != "happ-header" {
		t.Fatal("configured source was lost")
	}
	doc, _ := json.Marshal(result)
	for _, private := range []string{"hidden-edge", "SensitiveName", "super-secret", "sub-diagnostic", "00000000-0000-4000"} {
		if strings.Contains(string(doc), private) {
			t.Fatal("diagnostics exported private profile data")
		}
	}
	if err := os.WriteFile(e.d.Root.XrayConfig(), append(config, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if drifted := e.s.effectiveProfileDiagnostic(e.d.Ctx); drifted["state"] != "unconfirmed" || drifted["applied"] != nil {
		t.Fatalf("changed file was attributed to the running child: %v", drifted)
	}
}
