package keenetic

import (
	"encoding/json"

	"bytes"
	"log"
	"strings"

	"context"
	"testing"
	"time"

	"github.com/BROadmin/broray/areas/servers"
)

type wanSlowRouter struct {
	*fakeRouter
	delay time.Duration
}

func (r *wanSlowRouter) ShowText(ctx context.Context, command string) ([]string, error) {
	if command == "show running-config" {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(r.delay):
		}
	}
	return r.fakeRouter.ShowText(ctx, command)
}

func TestWANSlowInventory(t *testing.T) {
	h, r := egressHarness(t)
	h.d.App.T = &wanSlowRouter{h.r, 6760 * time.Millisecond}
	start := time.Now()
	cfg, err := servers.GenerateConfig(context.Background(), h.d, r)
	t.Log("elapsed", time.Since(start))
	if err != nil || projectedDevice(t, cfg) != "eth2.5" {
		t.Fatal("valid selection lost during slow read", err)
	}
}
func TestWANSnapshotBudget(t *testing.T) {
	h, r := egressHarness(t)
	h.d.App.T = &wanSlowRouter{h.r, 14050 * time.Millisecond}
	var logs bytes.Buffer
	h.d.Log = log.New(&logs, "", 0)
	cfg, err := servers.GenerateConfig(context.Background(), h.d, r)
	if err != nil || projectedDevice(t, cfg) != "eth2.5" {
		t.Fatal("failed slow inventory", err)
	}
	line := logs.String()
	if !strings.Contains(line, "VPN_EGRESS_TIMING stage=complete result=ok") || strings.Contains(line, vlanID) || strings.Contains(line, "eth2.5") || strings.Contains(line, "192.168.") {
		t.Fatal("timing missing or unsafe")
	}
	t.Log("long read accepted, timing sanitized")
}
func TestWANParentDeadline(t *testing.T) {
	h, _ := egressHarness(t)
	s := current.Load()
	var logs bytes.Buffer
	h.d.Log = log.New(&logs, "", 0)
	s.binding.mu.Lock()
	timer := time.AfterFunc(2*time.Second, func() { s.binding.mu.Unlock() })
	defer func() {
		if timer.Stop() {
			s.binding.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	start := time.Now()
	if d, err := s.vpnEgress(ctx); err == nil || d != "" || time.Since(start) > time.Second {
		t.Fatal("deadline lost waiting for snapshot")
	}
	if !strings.Contains(logs.String(), "stage=selection result=deadline") {
		t.Fatal("no selection deadline reason")
	}
}

type wanRoamingRouter struct {
	*wanSlowRouter
	reads int
	steps []string
}

func (r *wanRoamingRouter) Show(ctx context.Context, path string, out any) error {
	if path == "show/interface" {
		r.reads++
		r.steps = append(r.steps, "show")
		if r.reads == 2 {
			r.rci[path] = strings.Replace(egressInventory, `"via":"GigabitEthernet0/Vlan5"`, `"via":"UsbQmi0"`, 1)
		}
	}
	return r.fakeRouter.Show(ctx, path, out)
}
func (r *wanRoamingRouter) ShowText(ctx context.Context, cmd string) ([]string, error) {
	if cmd == "show running-config" {
		r.steps = append(r.steps, "capture")
	}
	return r.wanSlowRouter.ShowText(ctx, cmd)
}
func TestWANChangeWhileReading(t *testing.T) {
	h, rec := egressHarness(t)
	router := &wanRoamingRouter{wanSlowRouter: &wanSlowRouter{h.r, proxyInterval + 150*time.Millisecond}}
	h.d.App.T = router
	if cfg, err := servers.GenerateConfig(context.Background(), h.d, rec); err == nil || len(cfg) != 0 || router.reads != 2 {
		t.Fatalf("reads=%d events=%v rejected=%v bytes=%d switched=%v", router.reads, router.steps, err != nil, len(cfg), router.rci["show/interface"] != egressInventory)
	}
}

// An uplink can change even if the native lookup completes within a poll.
type wanNameRace struct {
	*fakeRouter
	changed bool
}

func (r *wanNameRace) ShowText(ctx context.Context, cmd string) ([]string, error) {
	lines, err := r.fakeRouter.ShowText(ctx, cmd)
	if cmd == upstreamShow {
		r.rci["show/interface"] = strings.Replace(egressInventory, `"via":"GigabitEthernet0/Vlan5"`, `"via":"UsbQmi0"`, 1)
		r.changed = true
	}
	return lines, err
}
func TestWANChangeDuringName(t *testing.T) {
	h, rec := egressHarness(t)
	router := &wanNameRace{fakeRouter: h.r}
	h.d.App.T = router
	cfg, err := servers.GenerateConfig(context.Background(), h.d, rec)
	if !router.changed || err == nil || len(cfg) != 0 {
		t.Fatalf("transition=%v rejected=%v bytes=%d", router.changed, err != nil, len(cfg))
	}
}

// Reattachment can keep the logical ID and change only the Linux device.
// Drop the stale render, then resolve the replacement on the next request.
type wanReattach struct {
	*fakeRouter
	next   string
	target string
}

func (r *wanReattach) ShowText(ctx context.Context, cmd string) ([]string, error) {
	answer, err := r.fakeRouter.ShowText(ctx, cmd)
	if cmd == r.target && r.next != "" {
		r.rci["show/interface"] = r.next
		r.next = ""
	}
	return answer, err
}
func TestWANReattachment(t *testing.T) {
	h, rec := egressHarness(t)
	router := &wanReattach{fakeRouter: h.r}
	h.d.App.T = router
	ctx := context.Background()
	for _, tc := range wanProfiles {
		t.Run(tc.profile, func(t *testing.T) {
			w := tc.w
			rows := wanRows(w, 9)
			row := rows[w.id].(map[string]any)
			row["system-name"] = w.device
			setWAN(t, h, w, rows)
			router.target = "show interface " + w.id + " system-name"
			row["system-name"] = "renew0"
			next, e := json.Marshal(rows)
			if e != nil {
				t.Fatal(e)
			}
			router.next = string(next)
			if cfg, e := servers.GenerateConfig(ctx, h.d, rec); e == nil || len(cfg) != 0 || router.next != "" {
				t.Fatal("did not reject device drift")
			}
			h.r.text[router.target] = []string{"system-name: renew0"}
			cfg, e := servers.GenerateConfig(ctx, h.d, rec)
			if e != nil || projectedDevice(t, cfg) != "renew0" {
				t.Fatal("new binding not rendered", e)
			}
		})
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("unexpected writes")
	}
}
func TestWANReadBudgetDuringSwitch(t *testing.T) {
	h, rec := egressHarness(t)
	router := &wanSlowRouter{h.r, 7100 * time.Millisecond}
	h.d.App.T = router
	w := wanCase{"L2TP5", "L2TP", "ppp5"}
	rows := wanRows(w, 12)
	setWAN(t, h, w, rows)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cfg, e := servers.GenerateConfig(ctx, h.d, rec)
	if e != nil || projectedDevice(t, cfg) != w.device {
		t.Fatal("failed selection with parent deadline", e)
	}
	if router.shows < 3 {
		t.Fatal("missing inventory confirmation")
	}
}
