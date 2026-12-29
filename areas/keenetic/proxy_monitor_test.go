package keenetic

import (
	"bytes"
	"errors"
	"log"
	"os"
	"strings"

	"context"
	kn "github.com/BROadmin/broray/internal/keenetic"
	"testing"
	"time"
)

func TestProxyWatchCachedDown(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.s.EnsureInterface(ctx); err != nil {
		t.Fatal(err)
	}
	waitIPv6(t, h.s, "unknown")
	st, err := h.s.status(ctx)
	if err != nil || st["healthy"] != true {
		t.Fatalf("baseline %v %v", st["healthy"], err)
	}
	name := st["interfaceName"].(string)
	previous := statusCacheTTL
	defer func() { statusCacheTTL = previous }()
	statusCacheTTL = 30 * time.Second
	h.r.resetCommands()
	h.r.text = map[string][]string{"show interface " + name: {"id: " + name, "type: Proxy", "link: down", "connected: no", "state: up", "uptime: 36", "summary:", "    link: running"}}
	got, err := h.s.statusCached(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got["healthy"] != false || got["link"] != false || got["connected"] != false {
		t.Fatalf("lost link while SOCKS is healthy: healthy=%v link=%v connected=%v", got["healthy"], got["link"], got["connected"])
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("monitor wrote to router")
	}
}

func TestProxyWatchTransitions(t *testing.T) {
	var w proxyWatch
	owner := receipt{InterfaceName: "Proxy7"}
	when := time.Unix(10000, 0)
	read := func(secs int, link, conn, age string) proxyReading {
		return parseProxyReading("Proxy7", []string{"id: Proxy7", "type: Proxy", "link: " + link, "connected: " + conn, "state: up", "uptime: " + age, "summary:", "           link: running"}, when.Add(time.Duration(secs)*time.Second))
	}
	put := func(p proxyReading, status string, drops uint64, unstable bool) {
		t.Helper()
		w.record(owner, p)
		got := w.view(owner, p.Checked)
		if got.Status != status || got.Drops != drops || got.Unstable != unstable {
			t.Fatalf("%+v", got)
		}
	}
	put(read(0, "up", "yes", "21"), "up", 0, false)
	put(read(4, "up", "yes", "24"), "up", 0, false)
	put(read(8, "down", "no", "28"), "down", 1, true)
	put(read(12, "down", "no", "32"), "down", 1, true)
	put(read(16, "up", "yes", "1"), "up", 1, true)
	put(read(20, "up", "yes", "2"), "up", 2, true)
	put(read(24, "up", "unknown", "6"), "unknown", 2, true)
	put(read(28, "up", "yes", "10"), "up", 2, true)
	if stale := w.view(owner, when.Add(38*time.Second)); stale.Status != "unknown" || stale.Link || stale.Connected {
		t.Fatal(stale)
	}
	put(read(90, "up", "yes", "72"), "up", 2, false)
	owner.Description = "new owner"
	put(read(94, "up", "yes", "4"), "up", 0, false)
	put(read(98, "up", "no", "9"), "down", 1, true)
}
func TestProxyWatchReadOnly(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.s.EnsureInterface(ctx); err != nil {
		t.Fatal(err)
	}
	waitIPv6(t, h.s, "unknown")
	h.r.resetCommands()
	r, ok := h.s.watchOwner()
	if !ok {
		t.Fatal("owner")
	}
	h.s.sampleProxy(ctx)
	if p := h.s.watch.view(r, time.Now()); p.Status != "up" {
		t.Fatal(p)
	}
	h.r.text = map[string][]string{"show interface " + r.InterfaceName: {"id: Wrong", "type: Proxy", "link: up", "connected: yes", "state: up"}}
	h.s.sampleProxy(ctx)
	if p := h.s.watch.view(r, time.Now()); p.Status != "unknown" || p.Drops != 0 {
		t.Fatal(p)
	}
	h.r.text["show interface "+r.InterfaceName] = []string{"id: " + r.InterfaceName, "type: Proxy", "link: down", "connected: no", "state: up"}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	h.s.observeProxy(canceled)
	if p := h.s.watch.view(r, time.Now()); p.Drops != 0 {
		t.Fatal(p)
	}
	h.s.sampleProxy(ctx)
	if p := h.s.watch.view(r, time.Now()); p.Status != "down" || p.Drops != 1 {
		t.Fatal(p)
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("mutating command")
	}
}

func TestProxyWatchEndpoint(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.s.EnsureInterface(ctx); err != nil {
		t.Fatal(err)
	}
	waitIPv6(t, h.s, "unknown")
	h.r.resetCommands()
	h.s.sampleProxy(ctx)
	got := h.call("GET", "/api/keenetic/proxy-runtime.cgi")
	if !got.Success || got.Data["status"] != "up" || got.Data["interfaceName"] != "Proxy0" {
		t.Fatal(got.Data)
	}
	h.r.connected = false
	h.s.sampleProxy(ctx)
	got = h.call("GET", "/api/keenetic/proxy-runtime.cgi")
	if !got.Success || got.Data["status"] != "down" || got.Data["unstable"] != true || got.Data["lastDrop"] == nil {
		t.Fatal(got.Data)
	}
	for _, k := range []string{"description", "upstream", "activeServer", "raw"} {
		if _, ok := got.Data[k]; ok {
			t.Fatalf("private field %s", k)
		}
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("observer changed interface")
	}
}

func TestProxyWatchController(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.s.EnsureInterface(ctx); err != nil {
		t.Fatal(err)
	}
	waitIPv6(t, h.s, "unknown")
	h.r.resetCommands()
	r, ok := h.s.watchOwner()
	if !ok {
		t.Fatal("owner")
	}
	fields := []string{"id: " + r.InterfaceName, "type: Proxy", "link: up", "connected: yes", "state: up", "summary:", " layer:", "  link: running", "  ipv4: disabled", "  ipv6: disabled", "  ctrl: running"}
	h.r.text = map[string][]string{"show interface " + r.InterfaceName: fields}
	h.s.sampleProxy(ctx)
	if p := h.s.watch.view(r, time.Now()); p.Status != "up" {
		t.Fatal("disabled IP layer alone does not establish a loss", p)
	}
	fields[10] = "  ctrl: pending"
	h.s.sampleProxy(ctx)
	if p := h.s.watch.view(r, time.Now()); p.Status != "down" || p.Drops != 1 {
		t.Fatal("pending control masked by top-level flags", p)
	}
	st, err := h.s.status(ctx)
	if err != nil || st["healthy"] != false || st["connected"] != false {
		t.Fatal("pending controller shown as connected", err, st["healthy"])
	}
	fields[10] = "  ctrl: running"
	fields[7] = "  link: pending"
	h.s.sampleProxy(ctx)
	if p := h.s.watch.view(r, time.Now()); p.Status != "down" || p.Drops != 1 {
		t.Fatal("nested link", p)
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("unexpected writes")
	}
}

func TestProxyWatchFieldWindow(t *testing.T) {
	var w proxyWatch
	owner := receipt{InterfaceName: "Proxy0"}
	var p proxyReading
	samples := []struct {
		stamp string
		lines []string
	}{
		{"2026-12-26T18:47:28Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: up", "connected: yes", "uptime: 15", "summary:", " layer:", "  conf: running", "  link: running", "  ipv4: disabled", "  ipv6: disabled", "  ctrl: running"}},
		{"2026-12-26T18:47:31Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: up", "connected: yes", "uptime: 19", "summary:", " layer:", "  conf: running", "  link: running", "  ipv4: disabled", "  ipv6: disabled", "  ctrl: running"}},
		{"2026-12-26T18:47:34Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: down", "connected: no", "uptime: 22", "summary:", " layer:", "  conf: running", "  link: pending", "  ipv4: disabled", "  ipv6: disabled", "  ctrl: pending"}},
		{"2026-12-26T18:47:38Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: down", "connected: no", "uptime: 1", "summary:", " layer:", "  conf: running", "  link: pending", "  ipv4: pending", "  ipv6: pending", "  ctrl: pending"}},
		{"2026-12-26T18:47:43Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: up", "connected: yes", "uptime: 5", "summary:", " layer:", "  conf: running", "  link: running", "  ipv4: running", "  ipv6: pending", "  ctrl: running"}},
		{"2026-12-26T18:47:46Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: up", "connected: yes", "uptime: 8", "summary:", " layer:", "  conf: running", "  link: running", "  ipv4: running", "  ipv6: running", "  ctrl: running"}},
		{"2026-12-26T18:47:50Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: up", "connected: yes", "uptime: 12", "summary:", " layer:", "  conf: running", "  link: running", "  ipv4: running", "  ipv6: running", "  ctrl: running"}},
		{"2026-12-26T18:47:54Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: up", "connected: yes", "uptime: 15", "summary:", " layer:", "  conf: running", "  link: running", "  ipv4: running", "  ipv6: running", "  ctrl: running"}},
		{"2026-12-26T18:47:57Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: up", "connected: yes", "uptime: 19", "summary:", " layer:", "  conf: running", "  link: running", "  ipv4: running", "  ipv6: running", "  ctrl: running"}},
		{"2026-12-26T18:48:01Z", []string{"id: Proxy0", "type: Proxy", "state: up", "link: up", "connected: yes", "uptime: 23", "summary:", " layer:", "  conf: running", "  link: running", "  ipv4: running", "  ipv6: running", "  ctrl: running"}},
	}
	for _, row := range samples {
		now, err := time.Parse(time.RFC3339, row.stamp)
		if err != nil {
			t.Fatal(err)
		}
		w.record(owner, parseProxyReading(owner.InterfaceName, row.lines, now))
		p = w.view(owner, now)
	}
	if p.Status != "up" || p.Drops != 1 || !p.Unstable || p.LastDrop == nil || p.LastDrop.Format(time.RFC3339) != "2026-12-26T18:47:34Z" {
		t.Fatal(p)
	}
	health := map[string]any{"severity": "ok", "operational": true, "actionRequired": false}
	st := map[string]any{"health": health, "ownershipConfirmed": true}
	addProxyObservation(st, p)
	if health["severity"] != "warning" || health["operational"] != true || health["actionRequired"] != false {
		t.Fatal(health)
	}
	health["severity"] = "error"
	addProxyObservation(st, p)
	if health["severity"] != "error" {
		t.Fatal("overrode a stronger fault")
	}
}

type watchTransport struct {
	kn.Transport
	callback func(context.Context, string) ([]string, error)
}

func (w watchTransport) ShowText(ctx context.Context, cmd string) ([]string, error) {
	return w.callback(ctx, cmd)
}

func TestProxyWatchReadFailure(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.s.EnsureInterface(ctx); err != nil {
		t.Fatal(err)
	}
	waitIPv6(t, h.s, "unknown")
	h.r.resetCommands()
	r, ok := h.s.watchOwner()
	if !ok {
		t.Fatal("owner")
	}
	h.s.sampleProxy(ctx)
	var logs bytes.Buffer
	h.d.Log = log.New(&logs, "", 0)
	calls := 0
	h.d.App.T = watchTransport{h.d.App.T, func(ctx context.Context, cmd string) ([]string, error) {
		calls++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Second || cmd != "show interface "+r.InterfaceName {
			t.Fatalf("unbounded read %q", cmd)
		}
		if calls == 1 {
			return nil, errors.New("private.invalid:443 auth=secret")
		}
		if err := os.Remove(h.s.receiptPath()); err != nil {
			t.Fatal(err)
		}
		return []string{"id: " + r.InterfaceName, "type: Proxy", "link: down", "connected: no", "state: up"}, nil
	}}
	h.s.sampleProxy(ctx)
	if p := h.s.watch.view(r, time.Now()); p.Status != "unknown" || p.Drops != 0 {
		t.Fatal(p)
	}
	h.s.sampleProxy(ctx)
	h.s.sampleProxy(ctx)
	if calls != 2 || len(h.r.commands()) != 0 {
		t.Fatal("read after removal or mutation", calls)
	}
	if strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "secret") || !strings.Contains(logs.String(), "result=unknown") {
		t.Fatal("logging contract")
	}
	if p := h.s.watch.view(r, time.Now()); p.Status != "unknown" || p.Drops != 0 {
		t.Fatal(p)
	}
}
