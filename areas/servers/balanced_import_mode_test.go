package servers

import (
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBAL01ManualJSONOffersSeparateImport(t *testing.T) {
	var profile map[string]any
	if err := json.Unmarshal([]byte(dualObserverSource), &profile); err != nil {
		t.Fatal(err)
	}
	delete(profile, "burstObservatory")
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	mixed := "[" + string(raw) + "," + dualObserverSource + ",\"socks://127.0.0.1:19099\"]"
	for _, sample := range []struct {
		name, body string
		profiles   int
		endpoints  int
	}{{"json", string(raw), 1, 3}, {"base64", base64.StdEncoding.EncodeToString(raw), 1, 3},
		{"array", mixed, 3, 7}} {
		t.Run(sample.name, func(t *testing.T) {
			env := newEnv(t)
			send := func(body map[string]any) resp {
				t.Helper()
				if body["uri"] == nil {
					body["uri"] = sample.body
				}
				payload, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				return call(t, "POST", "/api/servers/import.cgi", string(payload), nil)
			}
			initial := send(map[string]any{"preview": true})
			profiles := send(map[string]any{"preview": true, "importMode": "profile"})
			separate := send(map[string]any{"preview": true, "importMode": "servers"})
			choices, _ := get(initial.Body, "data", "importModeChoices").([]any)
			managed, _ := get(profiles.Body, "data", "items").([]any)
			items, _ := get(separate.Body, "data", "items").([]any)
			if initial.Code != 200 || profiles.Code != 200 || separate.Code != 200 ||
				len(choices) != 2 || len(managed) != sample.profiles || len(items) != sample.endpoints {
				t.Fatalf("unexpected choice or counts: initial=%d profiles=%d endpoints=%d counts=%d/%d/%d",
					initial.Code, profiles.Code, separate.Code, len(choices), len(managed), len(items))
			}
			if get(managed[0], "xrayProfile") == nil || get(separate.Body, "data", "importModeWarning") != importModeWarning {
				t.Fatal("managed summary or separate-mode warning is missing")
			}
			if sample.name == "array" {
				if opts, _ := get(managed[1], "observerChoices").([]any); len(opts) != 2 {
					t.Fatal("mixed arrays must retain the observer chooser")
				}
				selected := send(map[string]any{"preview": true, "importMode": "profile", "importItem": 2, "observer": "observatory"})
				if selected.Code != 200 || get(selected.Body, "data", "xrayProfile", "observer") != "observatory" {
					t.Fatal("the selected observer must affect only its chosen array item")
				}
			}
			firstKey := asString(get(items[0], "canonical"))
			if len(firstKey) != 64 || get(items[0], "xrayProfile") != nil || get(items[0], "protocol") != "socks" {
				t.Fatalf("unexpected standalone endpoint: %v", items[0])
			}
			if ids, err := RecordIDs(env.d); err != nil || len(ids) != 0 || len(env.applied) != 0 {
				t.Fatal("preview requests changed records or Xray")
			}
			for _, rejected := range []map[string]any{
				{"importMode": "servers"},
				{"importMode": "unknown", "preview": true},
				{"importMode": "servers", "importItem": 1.5, "importCanonical": firstKey},
				{"importMode": "servers", "importItem": 1, "importCanonical": strings.Repeat("0", 64)},
				{"uri": "socks://127.0.0.1:19099", "importMode": "servers", "importItem": 1, "importCanonical": firstKey},
			} {
				if response := send(rejected); response.Code == 200 {
					t.Fatalf("unconfirmed or invalid choice was accepted: %v", rejected)
				}
			}
			save := func() resp {
				return send(map[string]any{"importMode": "servers", "importItem": 1, "importCanonical": firstKey})
			}
			saved := save()
			id := asString(get(saved.Body, "data", "id"))
			if saved.Code != 200 || id == "" || get(save().Body, "data", "id") != id {
				t.Fatal("selected standalone endpoint was not saved idempotently")
			}
			rec, err := readRecordFile(RecordPath(env.d, id))
			if err != nil || rec["protocol"] != "socks" || balancedProfileDetails(rec) != nil {
				t.Fatal("saved item must have standalone endpoint semantics")
			}
			if ids, err := RecordIDs(env.d); err != nil || len(ids) != 1 || ActiveID(env.d) != "" || len(env.applied) != 0 {
				t.Fatal("import changed the active profile or saved an extra record")
			}
		})
	}
}

func TestBAL01StandaloneEndpointsKeepTheirTraffic(t *testing.T) {
	core := os.Getenv("BRORAY_XRAY_BIN")
	if core == "" {
		t.Skip("BRORAY_XRAY_BIN is required for the standalone traffic witness")
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(balancedPendingSource(t, "A")), &document); err != nil {
		t.Fatal(err)
	}
	var other map[string]any
	if err := json.Unmarshal([]byte(balancedPendingSource(t, "B")), &other); err != nil {
		t.Fatal(err)
	}
	outbound := other["outbounds"].([]any)[1].(map[string]any)
	outbound["tag"] = "retained-tag-b"
	document["outbounds"] = append(document["outbounds"].([]any), outbound)
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	env := newEnv(t)
	send := func(body map[string]any) resp {
		t.Helper()
		body["uri"], body["importMode"] = string(raw), "servers"
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return call(t, "POST", "/api/servers/import.cgi", string(payload), nil)
	}
	preview := send(map[string]any{"preview": true})
	items, _ := get(preview.Body, "data", "items").([]any)
	if preview.Code != 200 || len(items) != 2 {
		t.Fatal("two standalone endpoints did not appear in preview")
	}
	for index, marker := range []string{"A", "B"} {
		t.Run(marker, func(t *testing.T) {
			save := send(map[string]any{"importItem": index + 1, "importCanonical": get(items[index], "canonical")})
			id := asString(get(save.Body, "data", "id"))
			if save.Code != 200 || id == "" || ActiveID(env.d) != "" || len(env.applied) != 0 {
				t.Fatal("standalone commit did not save independently of apply")
			}
			record, err := readRecordFile(RecordPath(env.d, id))
			if err != nil {
				t.Fatal(err)
			}
			port := freeTCP(t)
			cfg, err := XrayConfig(record, GenSettings{Listen: "127.0.0.1", SocksPort: port}, "standalone import traffic")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(cfg), "\"balancers\"") || strings.Contains(string(cfg), "\"balancerTag\"") {
				t.Fatal("standalone config carried group routing")
			}
			startXray(t, core, filepath.Join(t.TempDir(), "standalone.json"), cfg, port, nil)
			endpoint := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port))
			tcp, udp := openBalancedPendingFlows(t, endpoint).Markers(t)
			if tcp != marker || udp != marker {
				t.Fatalf("standalone endpoint %s returned TCP=%q UDP=%q", marker, tcp, udp)
			}
			t.Logf("standalone %s: TCP and UDP reached its selected peer", marker)
		})
	}
}
