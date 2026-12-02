package ops

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/keenetic"
)

func TestR3511WANParsesOnlyOneActiveDefaultAndExactCounters(t *testing.T) {
	const row = "eth3\t00000000\t010200C0\t0003\t0\t0\t1000\t00000000\t0\t0\t0\n"
	const ignored = "eth0\t00000000\t010200C0\t0201\t0\t0\t50\t00000000\t0\t0\t0\n"
	for _, test := range []struct{ routes, want string }{
		{row + ignored, "eth3"},
		{row + strings.Replace(row, "eth3", "eth4", 1), ""},
		{ignored, ""},
	} {
		got, err := readWANDefault(strings.NewReader(test.routes))
		if err != nil || got != test.want {
			t.Fatalf("default device %q, want %q (%v)", got, test.want, err)
		}
	}
	const counters = "  eth3: 12502000 10 0 0 0 0 0 0 5300000 8 0 0 0 0 0 0\n"
	if rx, tx, ok := readWANCounters(strings.NewReader(counters), "eth3"); !ok || rx != 12502000 || tx != 5300000 {
		t.Fatalf("counter pair %d %d %v", rx, tx, ok)
	}
	if _, _, ok := readWANCounters(strings.NewReader(counters+counters), "eth3"); ok {
		t.Fatal("ambiguous counter rows accepted")
	}
}

func TestR3511WANSamplingRebasesOnDiscontinuity(t *testing.T) {
	start := time.Now()
	first := wanSample{interfaceID: keenetic.WANInterface{ID: "GigabitEthernet1", SystemName: "eth3"},
		generation: wanGeneration{ifindex: 4, carrier: 2, haveCarrier: true}, rx: 1000, tx: 2000, at: start}
	second := first
	second.rx += 12500000
	second.tx += 5000000
	second.at = start.Add(10 * time.Second)
	for _, scenario := range []struct {
		name   string
		change func(*wanSample)
	}{
		{"link-switch", func(s *wanSample) { s.interfaceID.SystemName = "eth4" }},
		{"same-name-recreated", func(s *wanSample) { s.generation.ifindex++ }},
		{"carrier-flap", func(s *wanSample) { s.generation.carrier++ }},
		{"receive-reset", func(s *wanSample) { s.rx = 0 }},
		{"transmit-reset", func(s *wanSample) { s.tx = 0 }},
		{"clock-rewind", func(s *wanSample) { s.at = start }},
		{"long-gap", func(s *wanSample) { s.at = start.Add(4 * time.Minute) }},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var sampler resourceSampler
			sampler.observeWAN(&first, false)
			if sampler.last.WAN != nil {
				t.Fatal("first counters are only a baseline")
			}
			sampler.observeWAN(&second, false)
			got := sampler.last.WAN
			if got == nil || math.Abs(got.DownloadMbps-10) > 1e-8 || math.Abs(got.UploadMbps-4) > 1e-8 || got.Stale {
				t.Fatalf("valid same-device speed missing: %+v", got)
			}
			changed := second
			changed.at = changed.at.Add(10 * time.Second)
			scenario.change(&changed)
			sampler.observeWAN(&changed, false)
			if sampler.last.WAN != nil {
				t.Fatalf("speed survived discontinuity: %+v", sampler.last.WAN)
			}
			next := changed
			next.at = next.at.Add(10 * time.Second)
			sampler.observeWAN(&next, false)
			if sampler.last.WAN == nil || sampler.last.WAN.DownloadMbps != 0 || sampler.last.WAN.UploadMbps != 0 {
				t.Fatalf("new stable series cannot report a real zero: %+v", sampler.last.WAN)
			}
		})
	}
	var sampler resourceSampler
	sampler.observeWAN(&first, false)
	sampler.observeWAN(&second, false)
	sampler.observeWAN(nil, true)
	if got := sampler.last.WAN; got == nil || !got.Stale || !got.CheckedAt.Equal(second.at) || sampler.wanBaseline != nil {
		t.Fatalf("failed read did not age the last measurement and invalidate baseline: %+v", got)
	}
	sampler.observeWAN(nil, false)
	if sampler.last.WAN != nil {
		t.Fatal("confirmed missing or ambiguous default must be unavailable")
	}
}
