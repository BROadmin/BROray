package servers

import (
	"bytes"
	"strings"
	"testing"

	"github.com/BROadmin/broray/modules/reserve"
)

func TestBalancedProfileReserveKeepsGraphOnColdPath(t *testing.T) {
	for _, strategy := range []string{"leastPing", "leastLoad"} {
		t.Run(strategy, func(t *testing.T) {
			const observer = "observatory"
			source := strings.Replace(dualObserverSource, "leastPing", strategy, 1)
			profile, err := BalancedProfileWithObserver(manualDualObserverProfile(source), observer)
			if err != nil {
				t.Fatal(err)
			}
			raw, marshalErr := Marshal(profile)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			f := newReserveRuntimeFixtureWithLinks(t, string(raw), "trojan://synthetic@127.0.0.1:2#Backup")
			if endpoint, ok := reserve.DiagnosticEndpoint(f.plan.config); !ok || endpoint != f.plan.endpoint {
				t.Fatal("protected diagnostic path missing from the balanced profile")
			}
			standby, prepareErr := f.e.s.prepareReserveStockRuntime(f.ctx, f.backup, f.plan.endpoint, false)
			if prepareErr != nil {
				t.Fatal(prepareErr)
			}
			roster := []string{f.plan.node.ID, f.backup}
			plans := map[string]reserveRuntimePlan{f.plan.node.ID: f.plan, f.backup: standby}
			f.e.s.reserveHotExperiment = true
			if _, hotErr := f.e.s.buildReserveHotPlan(f.plan, roster, plans); hotErr == nil || hotErr.Error() != "RESERVE_HOT_LAYOUT_UNSUPPORTED" {
				t.Fatalf("single-outbound hot layout must decline a balanced graph: %v", hotErr)
			}
			for _, current := range []reserveRuntimePlan{f.plan, standby} {
				unchanged := f.e.s.initialReserveHotPlan(current, roster, plans)
				if !bytes.Equal(unchanged.config, current.config) || unchanged.configSHA != current.configSHA || unchanged.hotSlot != "" {
					t.Fatal("ordinary plan was replaced by a lossy hot layout")
				}
			}
			sample := f.e.s.probeReserveRuntimeWith(f.ctx, f.binding, reserveVerifiedOutcome)
			if !sample.Verified || sample.ServerID != f.plan.node.ID || sample.Fingerprint != f.plan.node.Fingerprint {
				t.Fatalf("available result must bind to the whole profile: %+v", sample)
			}
			failed := f.e.s.probeReserveRuntime(f.ctx, f.binding)
			if !failed.Verified || failed.Verdict != "unhealthy" || failed.ServerID != f.plan.node.ID {
				t.Fatalf("an unavailable group must report failure for the whole profile: %+v", failed)
			}
		})
	}
}
