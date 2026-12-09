package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestHappMuxImport(t *testing.T) {
	const uri = "vless://00000000-0000-4000-8000-000000000001@edge.example.test:443?security=tls&type=tcp&encryption=none&fp=chrome&sni=edge.example.test#Fixture"
	const body = "#mux-enable: 1\n#mux-tcp-connections: 8\n#mux-xudp-connections: 4\n#mux-quic: skip\n"
	const wanted = `{"concurrency":8,"enabled":true,"xudpConcurrency":4,"xudpProxyUDP443":"skip"}`
	const native = `{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"edge.example.test","port":443,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none"}]}]},"streamSettings":{"network":"raw","security":"tls","tlsSettings":{"serverName":"edge.example.test","fingerprint":"chrome"}},"mux":{"enabled":false,"concurrency":0}}]}`
	h := []metaRecord{{"mux-enable", "1"}, {"mux-tcp-connections", "8"}, {"mux-xudp-connections", "4"}, {"mux-quic", "skip"}}
	tests := []struct {
		name, input, mux, origin, warn string
		headers                        []metaRecord
	}{
		{name: "plain", input: uri},
		{name: "header", input: uri, headers: h, mux: wanted, origin: "happ-header"},
		{name: "body", input: body + uri, mux: wanted, origin: "happ-body"},
		{name: "encoded", input: base64.RawURLEncoding.EncodeToString([]byte(body + uri)), mux: wanted, origin: "happ-body"},
		{name: "xhttp", input: body + strings.Replace(uri, "type=tcp", "type=xhttp&mode=packet-up", 1),
			mux: `{"concurrency":-1,"enabled":true,"xudpConcurrency":4,"xudpProxyUDP443":"skip"}`, origin: "happ-body", warn: "TCP Mux"},
		{name: "vision", input: body + strings.Replace(uri, "type=tcp", "type=tcp&flow=xtls-rprx-vision", 1),
			mux: `{"concurrency":-1,"enabled":true,"xudpConcurrency":4,"xudpProxyUDP443":"skip"}`, origin: "happ-body", warn: "TCP Mux"},
		{name: "field priority", input: native, headers: h, mux: `{"concurrency":0,"enabled":false,"xudpConcurrency":4,"xudpProxyUDP443":"skip"}`, origin: "profile", warn: "настройкой узла"},
		{name: "explicit zero and false", input: "#mux-enable: false\n#mux-tcp-connections: 0\n" + uri, headers: h, mux: `{"concurrency":0,"enabled":false,"xudpConcurrency":4,"xudpProxyUDP443":"skip"}`, origin: "happ-body", warn: "заголовке и тексте"},
		{name: "invalid", input: "#mux-enable: no\n#mux-tcp-connections: 50000\n#mux-quic: synthetic-private-value\n" + uri, warn: "mux-quic"},
		{name: "ambiguous", input: "#mux-tcp-connections: 0\n#mux-tcp-connections: -1\n" + uri, warn: "mux-tcp-connections"},
		{name: "unsupported", input: body + "hysteria2://secret@hy.example.test:443#Fixture", warn: "неприменимы"},
		{name: "socks default", input: body + "socks5://host.example.test:1080#Fixture", warn: "неприменимы"},
	}
	var stableID any
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			md := newMetadata()
			md.apply(tt.headers)
			ex, exErr := extractNodes([]byte(tt.input), md)
			if exErr != nil {
				t.Fatal(exErr)
			}
			st, stageErr := stageNodes("mux-fixture", ex, true, nil)
			if stageErr != nil || len(st.Records) != 1 {
				t.Fatalf("stage failed: %v", stageErr)
			}
			record := st.Records[0]
			if tt.name == "plain" {
				stableID = record["id"]
			}
			if record["protocol"] == "vless" && tt.name != "field priority" && tt.name != "xhttp" && tt.name != "vision" && record["id"] != stableID {
				t.Fatal("Mux changed endpoint identity")
			}
			if got, _ := sourceOf(record)["muxFields"].(map[string]any); tt.origin != "" && got["enabled"] != tt.origin {
				t.Fatalf("unexpected Mux provenance: %v", got)
			}
			config, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1"}, "audit")
			if err != nil {
				t.Fatal(err)
			}
			var parsed struct {
				Outbounds []struct{ Mux json.RawMessage }
			}
			if json.Unmarshal(config, &parsed) != nil || len(parsed.Outbounds) != 1 || string(parsed.Outbounds[0].Mux) != tt.mux {
				t.Fatal("generated Mux differs from expected fields")
			}
			warn := strings.Join(st.Warnings, "\n")
			if tt.warn != "" && !strings.Contains(warn, tt.warn) || strings.Contains(warn, "synthetic-private-value") {
				t.Fatalf("missing or private warning: %s", warn)
			}
		})
	}
	st, err := stageDocuments("mux-fixture", []sourceDocument{{body: []byte(body + uri)}, {body: []byte(native), format: "json"}}, newMetadata(), true, nil)
	if err != nil || len(st.Records) != 2 {
		t.Fatalf("alternate with explicit Mux must stay a distinct profile: %v", err)
	}
	out, _ := json.Marshal(st.Records[1]["mux"])
	if string(out) != `{"concurrency":0,"enabled":false}` {
		t.Fatalf("URI defaults leaked to another document: %s", out)
	}
}
