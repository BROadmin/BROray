package servers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/xraywire"
)

// In the isolated guest the only device is loopback renamed ppp7. A stale
// binding must never reach the test origin over the working default path.
func TestWANMissingDevice(t *testing.T) {
	if os.Getenv("BRORAY_WAN_GUEST") != "1" {
		t.Skip("requires isolated WAN guest")
	}
	dev, err := net.InterfaceByName("ppp7")
	if err != nil || dev.Flags&net.FlagLoopback == 0 {
		t.Fatal("missing controlled loopback")
	}
	if _, err := net.InterfaceByName("ppp8"); err == nil {
		t.Fatal("stale device unexpectedly exists")
	}
	bin := os.Getenv("BRORAY_XRAY_BIN")
	dir := t.TempDir()
	const uuid = "11111111-2222-4333-8444-555555555555"
	srvport := freeTCP(t)
	scfg := fmt.Sprintf(`{"log":{"loglevel":"warning"},"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"clients":[{"id":"%s"}],"decryption":"none"}}],"outbounds":[{"protocol":"freedom","sendThrough":"127.0.0.3","settings":{"finalRules":[{"action":"allow","ip":["127.0.0.0/8"]}]}}]}`, srvport, uuid)
	startXray(t, bin, filepath.Join(dir, "origin.json"), []byte(scfg), srvport, nil)
	var hits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if host != "127.0.0.3" {
			http.Error(w, "bypass", 403)
			return
		}
		io.WriteString(w, "via-vless")
	}))
	defer remote.Close()
	e := newEnv(t)
	link := fmt.Sprintf("vless://%s@127.0.0.1:%d?security=none&type=tcp&encryption=none#A", uuid, srvport)
	rec, err := ReadRecord(e.d, e.addServer(t, link))
	if err != nil {
		t.Fatal(err)
	}
	for i, selected := range []string{"", "ppp8", "ppp7"} {
		e.d.Svc.KeeneticVPNEgress = func(context.Context) (string, error) { return selected, nil }
		port := freeTCP(t)
		gs := e.s.genSettings(context.Background())
		gs.Listen = "127.0.0.1"
		gs.SocksPort = json.Number(fmt.Sprint(port))
		gs.LogLevel = "warning"
		cfg, err := XrayConfig(rec, gs, "uplink")
		if err != nil {
			t.Fatal(err)
		}
		cfg, err = xraywire.Project(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if selected != "" {
			expectVPNDevice(t, cfg, selected)
		}
		startXray(t, bin, filepath.Join(dir, fmt.Sprintf("c%d.json", i)), cfg, port, nil)
		addr, _ := url.Parse(fmt.Sprintf("socks5://127.0.0.1:%d", port))
		tr := &http.Transport{Proxy: http.ProxyURL(addr), DisableKeepAlives: true}
		c := http.Client{Transport: tr, Timeout: 7 * time.Second}
		before := hits.Load()
		resp, err := c.Get(remote.URL)
		if selected == "ppp8" {
			if resp != nil {
				resp.Body.Close()
			}
			if err == nil || hits.Load() != before {
				t.Fatal("missing WAN used a different link")
			}
			t.Log("stale binding refused, zero origin requests")
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != "via-vless" || resp.StatusCode != 200 || hits.Load() != before+1 {
			t.Fatal("origin verification", err)
		}
		t.Logf("case %d device %q: SOCKS to VLESS to origin verified HTTP 200", i, selected)
	}
	if hits.Load() != 2 {
		t.Fatal("unexpected extra request")
	}
}
