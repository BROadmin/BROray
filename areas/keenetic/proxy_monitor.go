package keenetic

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Link health belongs to the router, independently of the Xray server probe.
// This observer has no route, queue, process or configuration write authority.
const proxyInterval = 4 * time.Second

type proxyReading struct {
	IPv4Layer string     `json:"ipv4Layer,omitempty"`
	Name      string     `json:"interfaceName"`
	Status    string     `json:"status"`
	Link      bool       `json:"link"`
	Connected bool       `json:"connected"`
	State     string     `json:"state"`
	Uptime    *uint64    `json:"uptime,omitempty"`
	Checked   time.Time  `json:"checkedAt"`
	Drops     uint64     `json:"drops"`
	LastDrop  *time.Time `json:"lastDrop,omitempty"`
	Unstable  bool       `json:"unstable"`
}

type proxyWatch struct {
	mu     sync.Mutex
	gate   sync.Mutex
	owner  receipt
	latest proxyReading
	good   proxyReading // last unambiguous reading, retained through read errors
}

// ndmc prints a second link inside summary.layer. Control and link
// must both be ready when reported. IP layer labels can be disabled
// even while the tunnel is forwarding packets on KeeneticOS 5.02.
func proxyFields(lines []string) (map[string]string, map[string]string) {
	for i, l := range lines {
		if strings.TrimSpace(l) == "summary:" {
			v := keyValues(lines[:i])
			layers := keyValues(lines[i+1:])
			for k, target := range map[string]string{"link": "link", "ctrl": "connected"} {
				switch layers[k] {
				case "pending", "disabled", "down", "stopped":
					if v[target] != "" {
						v[target] = "pending"
					}
				}
			}
			return v, layers
		}
	}
	return keyValues(lines), nil
}

func parseProxyReading(name string, lines []string, now time.Time) proxyReading {
	p := proxyReading{Name: name, Status: "unknown", Checked: now}
	v, layers := proxyFields(lines)
	switch layers["ipv4"] {
	case "pending", "disabled", "running":
		p.IPv4Layer = layers["ipv4"]
	}
	if v["id"] != name || v["type"] != "Proxy" {
		return p
	}
	switch v["link"] {
	case "up":
		p.Link = true
	case "down", "pending":
	default:
		return p
	}
	switch v["connected"] {
	case "yes", "true":
		p.Connected = true
	case "no", "false", "pending":
	default:
		return p
	}
	switch v["state"] {
	case "up", "down", "pending":
		p.State = v["state"]
	default:
		return p
	}
	if seconds, err := strconv.ParseUint(v["uptime"], 10, 64); err == nil {
		p.Uptime = &seconds
	}
	p.Status = "down"
	if p.Link && p.Connected && p.State == "up" {
		p.Status = "up"
	}
	return p
}

func (w *proxyWatch) record(owner receipt, p proxyReading) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.owner != owner {
		w.owner = owner
		w.latest = proxyReading{}
		w.good = proxyReading{}
	}
	prev := w.good
	p.Drops, p.LastDrop = w.latest.Drops, w.latest.LastDrop
	event := p.Status
	changed := w.latest.Status != p.Status
	// A short outage can fall entirely between ticks. Compare ages with
	// monotonic elapsed time, allowing for whole seconds and CLI latency.
	if prev.Status == "up" && p.Status == "up" && prev.Uptime != nil && p.Uptime != nil {
		if float64(*p.Uptime)+2 < float64(*prev.Uptime)+p.Checked.Sub(prev.Checked).Seconds() {
			changed = true
			event = "reconnected"
		}
	}
	if event == "reconnected" || (prev.Status == "up" && p.Status == "down") {
		p.Drops++
		at := p.Checked
		p.LastDrop = &at
	}
	if p.Status != "unknown" {
		w.good = p
	}
	w.latest = p
	return event, changed
}

func (w *proxyWatch) view(owner receipt, now time.Time) proxyReading {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.latest
	if owner != w.owner || p.Name == "" {
		return proxyReading{Name: owner.InterfaceName, Status: "unknown"}
	}
	if now.Sub(p.Checked) > 2*proxyInterval || now.Before(p.Checked) {
		p = proxyReading{Name: p.Name, Status: "unknown", Checked: p.Checked, Drops: p.Drops, LastDrop: p.LastDrop}
	}
	p.Unstable = p.LastDrop != nil && now.Sub(*p.LastDrop) < time.Minute
	return p
}

func (s *service) watchOwner() (receipt, bool) {
	r, ok := s.loadReceipt()
	if !ok || !validName(r.InterfaceName) || r.Owner != "BROray" || r.Protocol != "socks5" ||
		!validIPv4(r.Upstream.Host) || !validPort(r.Upstream.Port) {
		return receipt{}, false
	}
	if r.SchemaVersion != 1 && !(r.SchemaVersion == 2 && acceptedContracts[r.Contract] && r.WriteProtocolSHA256 == writePolicySHA256 && len(r.RunningBlockSHA256) == 64 && r.RunningBlockSHA256 == r.StartupBlockSHA256) {
		return receipt{}, false
	}
	return r, true
}

func (s *service) sampleProxy(ctx context.Context) {
	w := &s.watch
	if ctx.Err() != nil || !w.gate.TryLock() {
		return
	}
	defer w.gate.Unlock()
	r, ok := s.watchOwner()
	if !ok {
		w.record(receipt{}, proxyReading{})
		return
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	lines, err := s.showText(bounded, "show interface "+r.InterfaceName)
	if ctx.Err() != nil {
		return
	}
	if after, valid := s.watchOwner(); !valid || after != r {
		w.record(receipt{}, proxyReading{})
		return
	}
	if err != nil || bounded.Err() != nil {
		lines = nil
	}
	p := parseProxyReading(r.InterfaceName, lines, time.Now())
	event, changed := w.record(r, p)
	if changed && s.d.Log != nil {
		s.d.Log.Printf("PROXY_INTERFACE_STATE interface=%s result=%s drops=%d", r.InterfaceName, event, w.view(r, p.Checked).Drops)
	}
}

func (s *service) observeProxy(ctx context.Context) {
	ticker := time.NewTicker(proxyInterval)
	defer ticker.Stop()
	for {
		s.sampleProxy(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Preserve snapshot health and stronger diagnostics. A recent drop deserves
// a warning on Home even if the link is already back on its next refresh.
func addProxyObservation(st map[string]any, p proxyReading) {
	st["proxyRuntime"] = p
	health, ok := st["health"].(map[string]any)
	if !ok || st["ownershipConfirmed"] != true || !p.Unstable || p.LastDrop == nil || health["severity"] != "ok" {
		return
	}
	health["severity"] = "warning"
	health["reasons"] = []any{map[string]any{
		"code":    "PROXY_RECENT_LOSS",
		"message": "За последнюю минуту прерывалась связь с интерфейсом " + p.Name + ".",
		"details": map[string]any{"lastDrop": p.LastDrop, "drops": p.Drops},
	}}
}
