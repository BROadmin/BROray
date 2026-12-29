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
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/xraywire"
)

// The standalone test VM has only its private loopback, named eth2.5 by
// the guest harness. The test itself never modifies host networking.
func TestVPNEgressTraffic(t *testing.T) {
	if os.Getenv("BRORAY_EGRESS_GUEST") != "1" {
		t.Skip("requires isolated egress VM")
	}
	dev, err := net.InterfaceByName("eth2.5")
	if err != nil || dev.Flags&net.FlagLoopback == 0 {
		t.Fatal("missing guest test device", err)
	}
	bin := os.Getenv("BRORAY_XRAY_BIN")
	cert, key, pin := selfSigned(t)
	dir := t.TempDir()
	const uuid = "11111111-2222-4333-8444-555555555555"
	srvport := freeTCP(t)
	scfg := fmt.Sprintf(`{"log":{"loglevel":"warning"},"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"clients":[{"id":"%s"}],"decryption":"none"},"streamSettings":{"network":"xhttp","xhttpSettings":{"path":"/x"},"security":"tls","tlsSettings":{"certificates":[{"certificateFile":%q,"keyFile":%q}]}}}],"outbounds":[{"protocol":"freedom","sendThrough":"127.0.0.3","settings":{"finalRules":[{"action":"allow","ip":["127.0.0.0/8"]}]}}]}`, srvport, uuid, cert, key)
	startXray(t, bin, filepath.Join(dir, "server.json"), []byte(scfg), srvport, nil)
	link := fmt.Sprintf("vless://%s@127.0.0.1:%d?security=tls&sni=localhost&pcs=%s&type=xhttp&path=/x&mode=auto&encryption=none#A", uuid, srvport, pin)
	e := newEnv(t)
	rec, err := ReadRecord(e.d, e.addServer(t, link))
	if err != nil {
		t.Fatal(err)
	}
	e.d.Svc.KeeneticVPNEgress = func(context.Context) (string, error) { return dev.Name, nil }
	port := freeTCP(t)
	gs := e.s.genSettings(context.Background())
	gs.Listen = "127.0.0.1"
	gs.SocksPort = json.Number(fmt.Sprint(port))
	gs.LogLevel = "warning"
	cfg, err := XrayConfig(rec, gs, "selected")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = xraywire.Project(cfg)
	if err != nil {
		t.Fatal(err)
	}
	expectVPNDevice(t, cfg, dev.Name)
	startXray(t, bin, filepath.Join(dir, "client.json"), cfg, port, nil)
	body := strings.Repeat("selected-uplink-", 8192)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if host != "127.0.0.3" {
			http.Error(w, "bypass", 403)
			return
		}
		io.WriteString(w, body)
	}))
	defer remote.Close()
	addr, _ := url.Parse(fmt.Sprintf("socks5://127.0.0.1:%d", port))
	tr := &http.Transport{Proxy: http.ProxyURL(addr)}
	defer tr.CloseIdleConnections()
	c := http.Client{Transport: tr, Timeout: 15 * time.Second}
	resp, err := c.Get(remote.URL)
	if err != nil {
		l, _ := os.ReadFile(gs.ErrorLog)
		t.Fatalf("request %v %.600s", err, l)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || string(got) != body {
		t.Fatalf("HTTP %d bytes %d %v", resp.StatusCode, len(got), err)
	}
	t.Logf("SOCKS5 -> Xray VLESS XHTTP TLS -> origin verified %d bytes through %s", len(got), dev.Name)
}
