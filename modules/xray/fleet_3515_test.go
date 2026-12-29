package xray

import (
	"context"
	"os"
	"testing"
)

func TestFleetLegacy(t *testing.T) {
	for _, protocol := range []string{"vless", "vmess", "trojan", "shadowsocks", "http", "socks"} {
		t.Run(protocol, func(t *testing.T) {
			endpoint := `"address":"127.0.0.1","port":443`
			switch protocol {
			case "vless", "vmess":
				endpoint = `"vnext":[{` + endpoint + `,"users":[{"id":"01234567-89ab-cdef-0123-456789abcdef","encryption":"none"}]}]`
			default:
				endpoint = `"servers":[{` + endpoint + `,"password":"secret","method":"aes-128-gcm"}]`
			}
			path := t.TempDir() + "/config.json"
			if err := os.WriteFile(path, []byte(`{"outbounds":[{"protocol":"`+protocol+`","settings":{`+endpoint+`}}]}`), 0600); err != nil {
				t.Fatal(err)
			}
			if err := Test(context.Background(), "/xray", path); err != nil {
				t.Fatal(err)
			}
		})
	}
}
