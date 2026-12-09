package servers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHappHysteriaPortHopInterval(t *testing.T) {
	const prefix = "hy2://test@hy.example:443,20000-20007/"
	for _, seconds := range []string{"5", "17", "30", "2147483647"} {
		t.Run(seconds, func(t *testing.T) {
			rec, err := ParseLink(prefix+"?mportHopInt="+seconds, "hop", nil)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := XrayConfig(rec, GenSettings{Listen: "127.0.0.1", SocksPort: 2080}, "hop")
			if err != nil {
				t.Fatal(err)
			}
			output, ok := decodeObject(cfg)
			if !ok {
				t.Fatal("invalid generated JSON")
			}
			proxy := output["outbounds"].([]any)[0]
			masks := get(proxy, "streamSettings", "finalmask", "udp").([]any)
			if !jsonValueEqual(get(masks[0], "settings", "interval"), json.Number(seconds)) ||
				get(masks[0], "settings", "remotePorts") != "443,20000-20007" {
				t.Fatal("incorrect port hopping configuration")
			}
			old, err := ParseLink(prefix, "old", nil)
			if err != nil {
				t.Fatal(err)
			}
			currentKey, _ := CanonicalKey(rec)
			oldKey, _ := CanonicalKey(old)
			if (currentKey == oldKey) != (seconds == "30") {
				t.Fatal("connection identity does not reflect the effective interval")
			}
		})
	}
	for _, bad := range []string{"", "0", "4", "-5", "5.5", "2147483648", "17&mportHopInt=17"} {
		if _, err := ParseLink(prefix+"?mportHopInt="+bad, "invalid", nil); err == nil {
			t.Errorf("accepted invalid interval %q", bad)
		}
	}
	if _, err := ParseLink("hy2://test@hy.example:443?mportHopInt=17", "single", nil); err == nil {
		t.Fatal("accepted a hopping interval without multiple ports")
	}
	for _, alias := range []string{"mport", "ports"} {
		rec, err := ParseLink("hysteria2://test@[2001:db8::1]:443?"+alias+"=20000-20007&mportHopInt=17", "query", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !jsonValueEqual(rec["port"], json.Number("443")) || get(rec, "hysteria", "ports") != "20000-20007" {
			t.Fatal("query aliases changed initial endpoint or hopping range")
		}
	}
	for _, input := range []string{
		prefix + "?mport=443,20000-20008",
		prefix + "?mport=443,20000-20007&ports=443,20000-20007",
		prefix + "?mport=443,invalid",
	} {
		if _, err := ParseLink(input, "conflict", nil); err == nil {
			t.Error("accepted a conflicting or malformed port range")
		}
	}
}

func TestHappServerDescriptionURIAndJSON(t *testing.T) {
	const description = "Тестовый узел · 🌐"
	const base = "vless://11111111-2222-4333-8444-555555555555@node.example:443?encryption=none"
	const jsonInput = `{"remarks":"Node","meta":{"serverDescription":"Тестовый узел · 🌐"},"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"node.example","port":443,"users":[{"id":"11111111-2222-4333-8444-555555555555","encryption":"none"}]}]}}]}`
	for name, input := range map[string]string{
		"uri-standard":  base + "#Node?serverDescription=" + url.PathEscape(base64.StdEncoding.EncodeToString([]byte(description))),
		"uri-url-safe":  base + "#Node?serverDescription=" + base64.RawURLEncoding.EncodeToString([]byte(description)),
		"json-profile":  jsonInput,
		"json-outbound": `{"tag":"Node","meta":{"serverDescription":"Тестовый узел · 🌐"},"protocol":"vless","settings":{"vnext":[{"address":"node.example","port":443,"users":[{"id":"11111111-2222-4333-8444-555555555555","encryption":"none"}]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec, err := ParseLink(input, "description", nil)
			if err != nil {
				t.Fatal(err)
			}
			if rec["name"] != "Node" || rec["serverDescription"] != description {
				t.Fatal("server description did not survive import as metadata")
			}
			plain, err := ParseLink(base+"#Node", "plain", nil)
			if err != nil {
				t.Fatal(err)
			}
			withMeta, _ := CanonicalKey(rec)
			withoutMeta, _ := CanonicalKey(plain)
			if withMeta != withoutMeta {
				t.Fatal("description changed connection identity")
			}
			cfg, err := XrayConfig(rec, GenSettings{Listen: "127.0.0.1", SocksPort: 2080}, "description")
			if err != nil || strings.Contains(string(cfg), "serverDescription") {
				t.Fatal("presentation metadata affected Xray", err)
			}
		})
	}
	for _, fragment := range []string{"Node?serverDescription=!", "Node?serverDescription=Qw&serverDescription=Qw", "Node?serverDescription=AA"} {
		if _, err := ParseLink(base+"#"+fragment, "invalid", nil); err == nil {
			t.Errorf("accepted invalid description fragment %q", fragment)
		}
	}
	invalidMeta := strings.Replace(jsonInput, `"Тестовый узел · 🌐"`, "55", 1)
	if _, err := ParseLink(invalidMeta, "invalid", nil); err == nil || !strings.Contains(err.Error(), "meta.serverDescription") {
		t.Fatal("invalid JSON description lacked its field diagnostic", err)
	}
}

func TestHappHopConfigurationAcceptedByXray(t *testing.T) {
	bin := os.Getenv("BRORAY_XRAY_BIN")
	if bin == "" {
		t.Skip("BRORAY_XRAY_BIN not set")
	}
	for _, connection := range []struct{ name, link string }{
		{"authority", "hy2://fixture@node.example:443,20000-20007/?mportHopInt=17"},
		{"query", "hysteria2://fixture@[2001:db8::1]:443/?mport=20000-20007&mportHopInt=5"},
	} {
		t.Run(connection.name, func(t *testing.T) {
			rec, err := ParseLink(connection.link, "hop", nil)
			if err != nil {
				t.Fatal(err)
			}
			data, err := XrayConfig(rec, GenSettings{Listen: "127.0.0.1", SocksPort: 2080}, "hop")
			if err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(config, data, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			output, err := exec.CommandContext(ctx, bin, "run", "-test", "-config", config).CombinedOutput()
			if err != nil {
				t.Fatalf("pinned Xray refused the generated configuration: %v\n%s", err, output)
			}
		})
	}
}
