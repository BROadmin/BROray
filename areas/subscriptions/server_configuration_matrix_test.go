package subscriptions

import (
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestServerConfigurationTransportProtectionMatrix(t *testing.T) {
	protocols := []string{"vless", "vmess", "trojan", "shadowsocks", "http", "socks"}
	transports := []struct {
		name     string
		settings map[string]any
		field    string
	}{
		{name: "raw"},
		{name: "ws", settings: map[string]any{"path": "/matrix-ws", "heartbeatPeriod": 17}, field: "heartbeatPeriod"},
		{name: "httpupgrade", settings: map[string]any{"path": "/matrix-upgrade", "host": "front.example.test"}, field: "path"},
		{name: "grpc", settings: map[string]any{"serviceName": "matrix.service", "multiMode": true}, field: "serviceName"},
		{name: "xhttp", settings: map[string]any{"path": "/matrix-xhttp", "mode": "packet-up"}, field: "mode"},
		{name: "kcp", settings: map[string]any{"mtu": 1350, "tti": 20}, field: "mtu"},
	}
	for _, protocol := range protocols {
		for _, transport := range transports {
			for _, security := range []string{"none", "tls", "reality"} {
				t.Run(protocol+"/"+transport.name+"/"+security, func(t *testing.T) {
					out := parserCoverageBase(protocol)
					stream := map[string]any{"network": transport.name, "security": security}
					out["streamSettings"] = stream
					if transport.settings != nil {
						stream[transport.name+"Settings"] = transport.settings
					}
					switch security {
					case "tls":
						stream["tlsSettings"] = map[string]any{
							"serverName": "front.example.test", "fingerprint": "chrome", "alpn": []any{"h2", "http/1.1"},
						}
					case "reality":
						reality, _ := parserCoverageGet(parserCoverageBase("reality"), "streamSettings.realitySettings")
						stream["realitySettings"] = reality
					}
					accepted := !(protocol == "trojan" && security == "none") &&
						(security != "reality" || transport.name == "raw" || transport.name == "grpc" || transport.name == "xhttp")
					staged, generated := parserCoverageStage(t, out, accepted)
					if !accepted {
						return
					}
					record := staged.Records[0]
					if record["network"] != transport.name || record["security"] != security {
						t.Fatal("import changed the connection mode")
					}
					if transport.name != "raw" || security != "none" {
						parserCoverageAssert(t, generated, "streamSettings.network", transport.name, false)
						if security != "none" {
							parserCoverageAssert(t, generated, "streamSettings.security", security, false)
						}
					}
					if transport.field != "" {
						parserCoverageAssert(t, generated, "streamSettings."+transport.name+"Settings."+transport.field,
							transport.settings[transport.field], false)
					}
					saved, err := servers.Marshal(record)
					if err != nil {
						t.Fatal(err)
					}
					restored, err := servers.DecodeBackupRecord(saved, record["id"].(string))
					if err != nil {
						t.Fatal(err)
					}
					again, err := servers.Outbound(restored)
					if err != nil || !jsonEqual(again, generated) {
						t.Fatal("readback changed generated Xray settings", err)
					}
				})
			}
		}
	}
}
