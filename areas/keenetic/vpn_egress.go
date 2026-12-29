package keenetic

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	kn "github.com/BROadmin/broray/internal/keenetic"
)

var errVPNEgress = errors.New("VPN_EGRESS_UNAVAILABLE: Не удалось подтвердить выбранное подключение VPN в Keenetic.")

// A via in show/interface can also be the automatic route to the local
// SOCKS listener. Only a literal native binding is a user selection.
// Reuse the expensive ownership check briefly across a burst of renders,
// never the interface health or the kernel name.
type vpnBinding struct {
	mu       sync.Mutex
	owner    receipt
	via      string
	selected string
	checked  time.Time
}

func (s *service) vpnEgress(ctx context.Context) (string, error) {
	return s.resolveVPNEgress(ctx, nil)
}

// On large configurations one native running-config read has taken 14 s.
// Respect a shorter parent deadline and leave time for inventory and ndmc.
const vpnEgressTimeout = 20 * time.Second

func (s *service) resolveVPNEgress(ctx context.Context, captured []string) (string, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, vpnEgressTimeout)
	defer cancel()
	stage := "owner"
	device, err := s.readVPNEgress(ctx, captured, &stage)
	elapsed := time.Since(start)
	if s.d.Log != nil && (err != nil || elapsed >= time.Second) {
		result := "ok"
		if err != nil {
			result = "unconfirmed"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				result = "deadline"
			} else if ctx.Err() != nil {
				result = "cancelled"
			}
		}
		// Never log a router response, identifier, interface name or upstream.
		s.d.Log.Printf("VPN_EGRESS_TIMING stage=%s result=%s total_ms=%d", stage, result, elapsed.Milliseconds())
	}
	return device, err
}

func (s *service) readVPNEgress(ctx context.Context, captured []string, stage *string) (string, error) {
	if _, err := os.Lstat(s.receiptPath()); os.IsNotExist(err) {
		return "", nil
	}
	r, ok := s.watchOwner()
	if !ok || s.d.App == nil || s.d.App.T == nil {
		return "", errVPNEgress
	}
	*stage = "inventory"

	var rows map[string]any
	inventoryErr := s.d.App.T.Show(ctx, "show/interface", &rows)
	if ctx.Err() != nil {
		return "", errVPNEgress
	}
	proxy, _ := rows[r.InterfaceName].(map[string]any)
	via, _ := proxy["via"].(string)
	*stage = "selection"
	id, err := s.explicitBinding(ctx, r, via, captured)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", nil
	}
	if inventoryErr != nil || ctx.Err() != nil || !confirmedVPNPath(rows, r, id) {
		return "", errVPNEgress
	}
	*stage = "system-name"
	lines, err := s.showText(ctx, "show interface "+id+" system-name")
	if err != nil || ctx.Err() != nil {
		return "", errVPNEgress
	}
	device := kn.UplinkSystemName(strings.Join(lines, "\n"))
	// A reconnect can change the kernel device between inventory and ndmc.
	// A stale or shared name must not quietly select a different WAN.
	if device == "" || !uniqueVPNDevice(rows, id, device) {
		return "", errVPNEgress
	}
	// A link may switch even during a fast lookup. Refresh into a new map
	// so a removed interface cannot survive a JSON merge.
	*stage = "inventory-recheck"
	var afterRows map[string]any
	if err := s.d.App.T.Show(ctx, "show/interface", &afterRows); err != nil ||
		!confirmedVPNPath(afterRows, r, id) || !uniqueVPNDevice(afterRows, id, device) {
		return "", errVPNEgress
	}
	*stage = "owner-recheck"
	after, ok := s.watchOwner()
	if !ok || after != r || ctx.Err() != nil {
		return "", errVPNEgress
	}
	*stage = "complete"
	return device, nil
}

func (s *service) explicitBinding(ctx context.Context, r receipt, via string, lines []string) (string, error) {
	cache := &s.binding
	if !cache.mu.TryLock() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return "", errVPNEgress
			case <-tick.C:
			}
			if cache.mu.TryLock() {
				break
			}
		}
	}
	defer cache.mu.Unlock()
	if ctx.Err() != nil {
		return "", errVPNEgress
	}
	if lines == nil && via != "" && cache.owner == r && cache.via == via && time.Since(cache.checked) < proxyInterval {
		return cache.selected, nil
	}
	cache.checked = time.Time{}
	var err error
	if lines == nil {
		lines, err = s.captureConfig(ctx, "running")
	}
	if err != nil || ctx.Err() != nil {
		return "", errVPNEgress
	}
	block, rc := extractBlock(lines, r.InterfaceName)
	if rc != blockOK || declarationCount(lines, r.InterfaceName) != 1 {
		return "", errVPNEgress
	}
	if r.SchemaVersion == 2 {
		if !sourceExact(lines, r.InterfaceName, r.Upstream.Host, r.Upstream.Port, r.Description, r.RunningBlockSHA256) {
			return "", errVPNEgress
		}
	} else if !legacyBlockExact(block, r.InterfaceName, r.Upstream.Host, r.Upstream.Port) {
		return "", errVPNEgress
	}
	var selected string
	for _, line := range block {
		if bindingValid(line) {
			selected = strings.TrimPrefix(line, "    proxy connect via ")
		}
	}
	if now, ok := s.watchOwner(); !ok || now != r {
		return "", errVPNEgress
	}
	if via != "" && (selected == via || selected == "" && strings.HasPrefix(via, "Bridge")) {
		cache.owner, cache.via, cache.selected, cache.checked = r, via, selected, time.Now()
	}
	return selected, nil
}

func confirmedVPNPath(rows map[string]any, r receipt, id string) bool {
	proxy, _ := rows[r.InterfaceName].(map[string]any)
	return proxy["id"] == r.InterfaceName && proxy["type"] == "Proxy" &&
		proxy["remote-endpoint-address"] == r.Upstream.Host && proxy["via"] == id &&
		kn.IsPublicUplink(rows, id)
}

func uniqueVPNDevice(rows map[string]any, selected, device string) bool {
	for id, raw := range rows {
		row, _ := raw.(map[string]any)
		if value, ok := row["system-name"]; ok {
			if id == selected && value != device || id != selected && value == device {
				return false
			}
		}
	}
	return true
}
