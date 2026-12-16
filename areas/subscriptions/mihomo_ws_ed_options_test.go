package subscriptions

import (
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashimport"
)

func TestMihomoWebSocketEDPathPrecedence(t *testing.T) {
	for _, spec := range []struct {
		name, path, expected, header string
		size                         int
	}{
		{"explicit-zero", "/socket?ed=0&token=357", "/socket?ed=0&token=357", "X-ED", 2048},
		{"explicit-positive", "/socket?token=357&ed=2048", "/socket?ed=2048&token=357", "X-ED", 8},
		{"first-duplicate-wins", "/socket?ed=0&ed=2048&token=357", "/socket?ed=0&ed=2048&token=357", "X-ED", 8},
		{"negative-disables", "/socket?ed=-1&token=357", "/socket?ed=0&token=357", "", 0},
		{"literal-empty-without-early-data", "/socket?ed=&token=357", "/socket?ed=&token=357", "", 0},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashEquivalent357WS()
			p["ws-opts"] = map[string]any{"path": spec.path, "max-early-data": spec.size, "early-data-header-name": spec.header}
			record := clashMapped357Roundtrip(t, p, map[string]any{"streamSettings.wsSettings.path": spec.expected})
			if spec.name == "negative-disables" {
				p["ws-opts"] = map[string]any{"path": spec.expected, "max-early-data": 0}
				control := clashMapped357Roundtrip(t, p, map[string]any{"streamSettings.wsSettings.path": spec.expected})
				got, gotErr := servers.CanonicalKey(record)
				want, wantErr := servers.CanonicalKey(control)
				if gotErr != nil || wantErr != nil || got != want {
					t.Fatal("negative ed and explicit zero have different connection identities")
				}
			}
		})
	}
}

func TestMihomoWebSocketEDPreservesUnavailableSource(t *testing.T) {
	for _, spec := range []struct {
		name, path string
		size       int
	}{
		{"non-numeric", "/socket?ed=bogus&token=357", 0},
		{"overflow", "/socket?ed=4294967296&token=357", 0},
		{"literal-empty-with-early-data", "/socket?ed=&token=357", 2048},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashEquivalent357WS()
			p["ws-opts"] = map[string]any{"path": spec.path, "max-early-data": spec.size, "early-data-header-name": "Sec-WebSocket-Protocol"}
			result, err := clashimport.ConvertNode(p, importChecks())
			if err != nil || result.Unavailable == nil || result.Capability == nil ||
				result.NativeOutbound != nil || result.Link != "" {
				t.Fatalf("non-equivalent path did not remain unavailable: %v", err)
			}
			preserved := result.Unavailable.Fields["ws-opts"].(map[string]any)
			if preserved["path"] != spec.path {
				t.Fatal("original query was lost")
			}
		})
	}
}

func TestMihomoWebSocketStaticOptionsDefaultXUDP(t *testing.T) {
	for _, spec := range []struct {
		name, host, version, path, rendered string
		tls                                 bool
		limit                               int
	}{
		{"headers", "192.0.2.1", "dual", "/socket", "/socket", false, 0},
		{"unordered-query", "2001:db8::1", "ipv6", "/socket?z=2&a=1", "/socket?z=2&a=1", false, 0},
		{"escaped-query", "192.0.2.1", "ipv4", "/socket?word=a%20b&word=c%2Fd", "/socket?word=a%20b&word=c%2Fd", false, 0},
		{"disabled-header", "edge.example.test", "ipv4", "/socket?ed=0&token=357", "/socket?ed=0&token=357", true, 2048},
		{"negative-disables", "edge.example.test", "ipv6", "/socket?ed=-1&token=357", "/socket?ed=0&token=357", true, 0},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("vless")
			p["network"], p["server"], p["udp"], p["ip-version"] = "ws", spec.host, true, spec.version
			if spec.tls {
				p["tls"], p["servername"], p["alpn"] = true, "origin.example.test", []any{"http/1.1"}
			}
			p["ws-opts"] = map[string]any{"path": spec.path, "max-early-data": spec.limit,
				"headers": map[string]any{"Host": "front.example.test", "X-Fixture-Route": "static"}}
			want := map[string]any{"streamSettings.wsSettings.path": spec.rendered,
				"streamSettings.wsSettings.headers.X-Fixture-Route": "static",
				"mux.enabled": true, "mux.concurrency": -1, "mux.xudpConcurrency": 16, "mux.xudpProxyUDP443": "allow"}
			implicit := clashMapped357Roundtrip(t, p, want)
			p["packet-encoding"] = "xudp"
			explicit := clashMapped357Roundtrip(t, p, want)
			left, leftErr := servers.Outbound(implicit)
			right, rightErr := servers.Outbound(explicit)
			if leftErr != nil || rightErr != nil || !jsonEqual(left, right) {
				t.Fatal("implicit and explicit XUDP generated different outbounds")
			}
		})
	}
}

func TestMihomoWebSocketDefaultXUDPOptionBoundaries(t *testing.T) {
	for _, spec := range []struct {
		name, path string
		headers    map[string]any
	}{
		{"default-host-with-query", "/socket?token=357", nil},
		{"positive-early-data", "/socket?ed=2048&token=357", map[string]any{"Host": "front.example.test"}},
		{"duplicate-ed", "/socket?ed=0&ed=2048", map[string]any{"Host": "front.example.test"}},
		{"unverified-headers", "/socket", map[string]any{"Host": "front.example.test", "Origin": "https://origin.example.test"}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("vless")
			p["network"], p["server"], p["udp"], p["ip-version"] = "ws", "192.0.2.1", true, "dual"
			ws := map[string]any{"path": spec.path}
			if spec.headers != nil {
				ws["headers"] = spec.headers
			}
			p["ws-opts"] = ws
			record := clashMapped357Roundtrip(t, p, map[string]any{"streamSettings.wsSettings.path": spec.path})
			outbound, err := servers.Outbound(record)
			if err != nil || outbound["mux"] != nil {
				t.Fatal("unverified WebSocket options enabled implicit XUDP")
			}
		})
	}
}

func TestMihomoWebSocketTLSDefaultHost(t *testing.T) {
	p := clashMapped357Base("vless")
	p["network"], p["server"], p["client-fingerprint"] = "ws", "2001:db8::1", "chrome"
	p["tls"], p["udp"], p["servername"] = true, true, "edge.fixture.test"
	fields := map[string]any{
		"streamSettings.wsSettings.host":         "2001:db8::1",
		"streamSettings.wsSettings.path":         "/",
		"streamSettings.tlsSettings.serverName":  "edge.fixture.test",
		"streamSettings.tlsSettings.fingerprint": "hellochrome_133",
		"mux.xudpProxyUDP443":                    "allow",
	}
	clashMapped357Roundtrip(t, p, fields)
	p["ws-opts"] = map[string]any{"path": "/socket?token=357", "headers": map[string]any{"X-Fixture-Route": "static"}}
	fields["streamSettings.wsSettings.path"] = "/socket?token=357"
	fields["streamSettings.wsSettings.headers.X-Fixture-Route"] = "static"
	clashMapped357Roundtrip(t, p, fields)
	p["ws-opts"] = map[string]any{"path": "/socket?ed=2048"}
	early := clashMapped357Roundtrip(t, p, map[string]any{"streamSettings.wsSettings.path": "/socket?ed=2048"})
	outbound, err := servers.Outbound(early)
	if err != nil || outbound["mux"] != nil {
		t.Fatal("enabled WebSocket early data entered the default Host mapping", err)
	}
}

func TestMihomoWebSocketTLSDefaultHostLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&fp=firefox&type=ws&path=%2Fcarrier-compat#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: ws
    tls: true
    servername: edge.fixture.test
    client-fingerprint: firefox
    udp: true
    ws-opts: {path: /carrier-compat}
`
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		_, hasHost := clashMapped357At(out, "streamSettings.wsSettings.host")
		return err == nil && !hasHost && out["mux"] == nil
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		host, _ := clashMapped357At(out, "streamSettings.wsSettings.host")
		sni, _ := clashMapped357At(out, "streamSettings.tlsSettings.serverName")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		return err == nil && host == "192.0.2.1" && sni == "edge.fixture.test" && udp443 == "allow"
	})
}
