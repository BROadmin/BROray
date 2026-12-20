package servers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestEndpointPortBoundaries(t *testing.T) {
	for _, raw := range []string{"1", "443", "65535", "0", "65536", "443.5", "443.00000000000000001", "65535.000000000001"} {
		valid := raw == "1" || raw == "443" || raw == "65535"
		t.Run(raw, func(t *testing.T) {
			rec, err := ParseLink("vless://test@example.test:443?security=tls", "port-test", nil)
			if err != nil {
				t.Fatal(err)
			}
			rec["port"] = json.Number(raw)
			if (Validate(rec, "stored") == nil) != valid {
				t.Errorf("stored VLESS port %s, want valid=%v", raw, valid)
			}
			download := map[string]any{"network": "xhttp", "address": "edge.example.test", "port": json.Number(raw)}
			if downloadSettingsValid(download) != valid {
				t.Errorf("XHTTP download port %s, want valid=%v", raw, valid)
			}
			for _, kind := range []string{"xdrive", "masque"} {
				out := nativeTestOutbound(kind)
				endpoint := out["settings"].(map[string]any)
				if kind == "xdrive" {
					endpoint = endpoint["vnext"].([]any)[0].(map[string]any)
				}
				stored := parseNativeFixture(t, out)
				stored["port"] = json.Number(raw)
				if (Validate(stored, "stored") == nil) != valid {
					t.Errorf("stored %s port %s, want valid=%v", kind, raw, valid)
				}
				endpoint["port"] = json.Number(raw)
				data, err := json.Marshal(out)
				if err != nil {
					t.Fatal(err)
				}
				r, err := ParseLink(string(data), "port-test", nil)
				if (err == nil) != valid || (valid && fmt.Sprint(r["port"]) != raw) {
					t.Errorf("%s imported port %s, want valid=%v, err=%v", kind, raw, valid, err)
				}
			}
		})
	}
}

func TestServerRecordTrailingData(t *testing.T) {
	rec, err := ParseLink("vless://test@example.test:443?security=tls", "port-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "port-test.json")
	for _, suffix := range []string{"", " \t\r\n", "!", "{", "null", " {}", "/*"} {
		data := []byte(string(raw) + suffix)
		valid := suffix == "" || suffix == " \t\r\n"
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readRecordFile(path); (err == nil) != valid {
			t.Errorf("file suffix %q, want valid=%v, err=%v", suffix, valid, err)
		}
		if _, err := DecodeBackupRecord(data, "test"); (err == nil) != valid {
			t.Errorf("backup suffix %q, want valid=%v, err=%v", suffix, valid, err)
		}
	}
}
