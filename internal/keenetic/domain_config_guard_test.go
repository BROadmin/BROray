package keenetic

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type domainConfigPair struct {
	Transport
	running []string
	startup []string
}

func (p *domainConfigPair) RunningConfig(context.Context) ([]string, error) { return p.running, nil }
func (p *domainConfigPair) StartupConfig(context.Context) ([]string, error) { return p.startup, nil }

func TestDomainConfigCheckpointRejectsUnrelatedAndUnknownChanges(t *testing.T) {
	const group, iface = "broray-pending", "Proxy0"
	base := []string{"system", "    nested-setting", "ip route 192.0.2.0 255.255.255.0 ISP"}
	owned := append(slices.Clone(base), "object-group fqdn "+group, "    include one.example",
		"dns-proxy", "    route object-group "+group+" "+iface+" auto reject")
	p := &domainConfigPair{running: owned, startup: slices.Clone(owned)}
	var checkpoint string
	persist := func(hash string) error { checkpoint = hash; return nil }
	ctx := WithDomainConfigGuard(t.Context(), p, "", persist)
	if partial, err := CheckDomainConfig(ctx, group, iface); err != nil || partial || len(checkpoint) != 64 {
		t.Fatalf("matching before-image was not recorded: %v %v", partial, err)
	}

	p.running = slices.Clone(base)
	reopened := WithDomainConfigGuard(t.Context(), p, checkpoint, persist)
	if partial, err := CheckDomainConfig(reopened, group, iface); err != nil || !partial {
		t.Fatalf("could not resume the exact pending removal: %v %v", partial, err)
	}
	noReceipt := WithDomainConfigGuard(t.Context(), p, "", persist)
	if _, err := CheckDomainConfig(noReceipt, group, iface); !errors.Is(err, ErrDomainCancelConfigUnconfirmed) {
		t.Fatal("resumed without a saved checkpoint", err)
	}

	cases := map[string][]string{
		"unrelated edit":  append(slices.Clone(base), "ip route 198.51.100.0 255.255.255.0 ISP"),
		"foreign route":   append(slices.Clone(base), "dns-proxy", "    route object-group "+group+" Proxy9 auto reject"),
		"foreign ref":     append(slices.Clone(base), "other-setting "+group),
		"duplicate ref":   append(slices.Clone(owned), "dns-proxy route object-group "+group+" "+iface+" auto reject"),
		"changed nesting": {"system", "        nested-setting", base[2]},
	}
	for name, running := range cases {
		t.Run(name, func(t *testing.T) {
			p.running = running
			if _, err := CheckDomainConfig(reopened, group, iface); !errors.Is(err, ErrDomainCancelConfigUnconfirmed) {
				t.Fatal("inconsistent configuration accepted", err)
			}
		})
	}
	p.running = base
	p.startup = slices.Clone(owned)
	p.startup[len(base)+1] = "    include changed.example"
	if _, err := CheckDomainConfig(reopened, group, iface); !errors.Is(err, ErrDomainCancelConfigUnconfirmed) {
		t.Fatal("different saved group accepted", err)
	}
}
