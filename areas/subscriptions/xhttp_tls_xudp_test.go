package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

const (
	xhttpTLSFixtureName = "vision.fixture.test"
	xhttpTLSFixturePin  = "df5688673d0a2bac74a87c905999882a84c457e65410a57b35196d6ee3f8b529"
	xhttpTLSFixturePath = "/synthetic-xhttp-tls/"
)

func xhttpTLSFixtureProxy(mode string, alpn []any, separate bool) map[string]any {
	p := mihomoCompatibleVLESS("xhttp")
	p["tls"], p["packet-encoding"] = true, "xudp"
	p["servername"], p["fingerprint"] = xhttpTLSFixtureName, xhttpTLSFixturePin
	if len(alpn) > 0 {
		p["alpn"] = alpn
	}
	xhttp := map[string]any{"path": xhttpTLSFixturePath, "host": xhttpTLSFixtureName, "mode": mode}
	if separate {
		xhttp["download-settings"] = map[string]any{"port": 39182}
	}
	p["xhttp-opts"] = xhttp
	return p
}

func TestXHTTPTLSXUDP(t *testing.T) {
	for _, profile := range []struct {
		name  string
		alpn  []any
		modes []string
	}{
		{"default", nil, []string{"auto", "stream-one", "stream-up", "packet-up"}},
		{"h2", []any{"h2"}, []string{"auto", "stream-one", "stream-up", "packet-up"}},
		{"mixed", []any{"h2", "http/1.1"}, []string{"auto", "stream-one", "stream-up", "packet-up"}},
		{"h1", []any{"http/1.1"}, []string{"auto", "packet-up"}},
	} {
		for _, mode := range profile.modes {
			for _, separate := range []bool{false, true} {
				if separate && mode == "stream-one" {
					continue
				}
				name := "tls-" + profile.name + "-" + mode
				want := map[string]any{
					"mux.enabled": true, "mux.concurrency": -1, "mux.xudpConcurrency": 16, "mux.xudpProxyUDP443": "allow",
					"streamSettings.security": "tls", "streamSettings.tlsSettings.serverName": xhttpTLSFixtureName,
					"streamSettings.xhttpSettings.mode": mode,
				}
				if len(profile.alpn) > 0 {
					want["streamSettings.tlsSettings.alpn"] = profile.alpn
				}
				if separate {
					name += "-split"
					want["streamSettings.xhttpSettings.extra.downloadSettings.port"] = 39182
					want["streamSettings.xhttpSettings.extra.downloadSettings.security"] = "tls"
				}
				t.Run(name, func(t *testing.T) {
					p := xhttpTLSFixtureProxy(mode, profile.alpn, separate)
					testMihomoCompatibleConfig(t, name, p, want)
					p["client-fingerprint"] = "chrome"
					want["streamSettings.tlsSettings.fingerprint"] = "chrome"
					testMihomoCompatibleConfig(t, name+"-chrome", p, want)
				})
			}
		}
	}
}

func TestXHTTPTLSXUDPUnsupported(t *testing.T) {
	for _, c := range []struct {
		name, mode string
		alpn       []any
		down       map[string]any
	}{
		{"http1-stream-up", "stream-up", []any{"http/1.1"}, nil},
		{"http1-stream-one", "stream-one", []any{"http/1.1"}, nil},
		{"http3-split-with-hostname", "auto", []any{"h3"}, map[string]any{"port": 39182, "server": "down.fixture.test"}},
		{"downlink-no-tls", "auto", []any{"h2"}, map[string]any{"port": 39182, "tls": false}},
		{"downlink-forced-http1", "auto", []any{"h2"}, map[string]any{"port": 39182, "alpn": []any{"http/1.1"}}},
		{"downlink-unsupported-fingerprint", "auto", []any{"h2"}, map[string]any{"port": 39182, "client-fingerprint": "firefox"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := xhttpTLSFixtureProxy(c.mode, c.alpn, c.down != nil)
			if c.down != nil {
				p["xhttp-opts"].(map[string]any)["download-settings"] = c.down
			}
			clashEquivalent357Unavailable(t, p)
		})
	}
}

func TestXHTTPTLSConfigParity(t *testing.T) {
	const mode = "stream-up"
	const uuid = "00000000-0000-4000-8000-000000000001"

	tls := map[string]any{"serverName": xhttpTLSFixtureName, "alpn": []any{"h2"}, "pinnedPeerCertSha256": xhttpTLSFixturePin}
	down := map[string]any{
		"address": "127.0.0.1", "port": 39182, "network": "xhttp", "security": "tls", "tlsSettings": tls,
		"xhttpSettings": map[string]any{"path": xhttpTLSFixturePath, "host": "down.fixture.test", "mode": mode,
			"extra": map[string]any{"noGRPCHeader": false, "xmux": map[string]any{"hKeepAlivePeriod": 0}}},
	}
	extra := map[string]any{"noGRPCHeader": false, "xmux": map[string]any{"hKeepAlivePeriod": 0}, "downloadSettings": down}
	xhttp := map[string]any{"path": xhttpTLSFixturePath, "host": xhttpTLSFixtureName, "mode": mode, "extra": extra}
	outbound := map[string]any{
		"protocol": "vless", "tag": "xhttp-parity",
		"settings": map[string]any{"vnext": []any{map[string]any{
			"address": "127.0.0.1", "port": 39180,
			"users": []any{map[string]any{"id": uuid, "encryption": "none"}},
		}}},
		"streamSettings": map[string]any{"network": "xhttp", "security": "tls", "tlsSettings": tls, "xhttpSettings": xhttp},
		"mux":            map[string]any{"enabled": true, "concurrency": -1, "xudpConcurrency": 16, "xudpProxyUDP443": "allow"},
	}
	rawExtra, err := json.Marshal(extra)
	if err != nil {
		t.Fatal(err)
	}
	rawProfile, err := json.Marshal(map[string]any{"outbounds": []any{outbound}})
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{
		"type": {"xhttp"}, "security": {"tls"}, "sni": {xhttpTLSFixtureName}, "host": {xhttpTLSFixtureName},
		"alpn": {"h2"}, "pcs": {xhttpTLSFixturePin}, "path": {xhttpTLSFixturePath},
		"mode": {mode}, "encryption": {"none"}, "extra": {string(rawExtra)},
	}
	uri := fmt.Sprintf("vless://%s@127.0.0.1:39180?%s#xhttp-parity", uuid, q.Encode())
	const yaml = `proxies:
  - name: xhttp-parity
    type: vless
    server: 127.0.0.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000001
    network: xhttp
    tls: true
    servername: vision.fixture.test
    fingerprint: df5688673d0a2bac74a87c905999882a84c457e65410a57b35196d6ee3f8b529
    alpn: [h2]
    udp: true
    packet-encoding: xudp
    xhttp-opts:
      mode: stream-up
      path: /synthetic-xhttp-tls/
      host: vision.fixture.test
      no-grpc-header: false
      reuse-settings:
        h-keep-alive-period: 0
      download-settings:
        port: 39182
        host: down.fixture.test
`
	fields := []string{
		"protocol", "settings.vnext.0.address", "settings.vnext.0.port", "settings.vnext.0.users.0.id",
		"streamSettings.network", "streamSettings.security", "streamSettings.tlsSettings.serverName",
		"streamSettings.tlsSettings.alpn", "streamSettings.tlsSettings.pinnedPeerCertSha256",
		"streamSettings.xhttpSettings.path", "streamSettings.xhttpSettings.host", "streamSettings.xhttpSettings.mode",
		"streamSettings.xhttpSettings.extra.noGRPCHeader", "streamSettings.xhttpSettings.extra.xmux.hKeepAlivePeriod",
		"streamSettings.xhttpSettings.extra.downloadSettings",
		"mux.enabled", "mux.concurrency", "mux.xudpConcurrency", "mux.xudpProxyUDP443",
	}
	const mux = "#mux-enable: 1\n#mux-tcp-connections: -1\n#mux-xudp-connections: 16\n#mux-quic: allow\n"
	for _, example := range []struct{ name, body string }{
		{"happ-uri", mux + uri},
		{"happ-json", string(rawProfile)},
		{"mihomo-yaml", yaml},
	} {
		t.Run(example.name, func(t *testing.T) {
			nodes, problem := extractNodes([]byte(example.body), newMetadata())
			if problem != nil {
				t.Fatal(problem)
			}
			stage, problem := stageNodes("xhttp-tls-parity", nodes, true, nil)
			if problem != nil || len(stage.Records) != 1 || stage.Rejected != 0 {
				t.Fatalf("profile import failed: %v", problem)
			}
			cfg, err := servers.XrayConfig(stage.Records[0], servers.GenSettings{
				Listen: "127.0.0.1", SocksPort: json.Number("39181"),
			}, "xhttp-tls-parity")
			if err != nil {
				t.Fatal(err)
			}
			var effective map[string]any
			if err := json.Unmarshal(cfg, &effective); err != nil {
				t.Fatal(err)
			}
			for _, field := range fields {
				want, _ := clashMapped357At(outbound, field)
				got, exists := clashMapped357At(effective, "outbounds.0."+field)
				if !exists || !jsonEqual(got, want) {
					t.Errorf("%s changed (got %v, want %v)", field, got, want)
				}
			}
			t.Logf("BR_XHTTP_PARITY_%s=%s", example.name, base64.StdEncoding.EncodeToString(cfg))
		})
	}
}

func TestMihomoXHTTPDefaultEncoderLiveRefresh(t *testing.T) {
	const legacy = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&type=xhttp&path=%2Fxudp-refresh%2F&mode=packet-up#Carrier"
	const source = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: xhttp
    tls: true
    servername: edge.fixture.test
    udp: true
    xhttp-opts: {path: /xudp-refresh/, mode: packet-up}
`
	testMihomoEncoderLiveRefresh(t, legacy, source, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		_, hasMux := out["mux"]
		return err == nil && !hasMux
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		tcp, _ := clashMapped357At(out, "mux.concurrency")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		return err == nil && jsonEqual(tcp, -1) && udp443 == "allow"
	})
}
