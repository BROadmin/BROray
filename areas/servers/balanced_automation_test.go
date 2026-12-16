package servers

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

func balancedAutomationLink(t *testing.T, endpoint int) string {
	t.Helper()
	source := strings.Replace(dualObserverSource, "11081", strconv.Itoa(endpoint), 1)
	profile, err := BalancedProfileWithObserver(manualDualObserverProfile(source), "observatory")
	if err != nil {
		t.Fatal(err)
	}
	raw, marshalErr := Marshal(profile)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	return string(raw)
}

func writeBalancedAutomation(t *testing.T, e *fakeEnv, enable bool, preferred string) {
	t.Helper()
	if err := compat.WriteJSON(autoSwitchFile(e.d), map[string]any{
		"schemaVersion": 3, "enabled": enable, "failureThreshold": 1, "cooldownMinutes": 10,
		"minimumRating": "acceptable", "selectionRule": "preferred", "preferredServerId": preferred,
		"qualityRefreshEnabled": false, "qualityRefreshIntervalMinutes": 60,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBalancedProfileAutomationModeOwnership(t *testing.T) {
	for _, mode := range []struct {
		name        string
		auto, spare bool
	}{
		{"manual", false, false}, {"auto", true, false}, {"reserve", false, true}, {"both", true, true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			e := newEnv(t)
			if err := os.Link(os.Getenv("BRORAY_XRAY_BIN"), e.d.Root.XrayBinary()); err != nil {
				t.Fatal("link pinned test core:", err)
			}
			active := e.addServer(t, balancedAutomationLink(t, 11081))
			backup := e.addServer(t, "trojan://synthetic@127.0.0.1:2#Backup")
			e.probeOK[backup] = true
			if _, err := e.s.activate(active); err != nil {
				t.Fatal(err)
			}
			if e.s.runtimeContext(active) == "" {
				t.Fatal("managed profile has no runtime identity")
			}
			writeBalancedAutomation(t, e, mode.auto, backup)
			writeReserveAutomatic(t, e, active, backup, mode.spare)
			e.health.Store("unhealthy")
			if err := e.s.enqueueDue(); err != nil {
				t.Fatal(err)
			}
			health, ordinary := e.d.Queue.FindLive(actionHealth, active)
			_, reserveOwned := e.d.Queue.FindLive(compat.ReserveSwitchAction, compat.ReserveOperationTarget)
			if ordinary == mode.spare || reserveOwned != mode.spare || ActiveID(e.d) != active {
				t.Fatalf("wrong automation owner: ordinary=%t reserve=%t", ordinary, reserveOwned)
			}
			if mode.spare {
				return
			}
			runReserveQueue(t, e)
			waitReq(t, e, health.RequestID, "completed")
			if !mode.auto {
				state, _ := readObjectFile(stateFile(e.d))
				if ActiveID(e.d) != active || state["status"] != "disabled" {
					t.Fatal("manual mode changed the active profile")
				}
				return
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				state, _ := readObjectFile(stateFile(e.d))
				if ActiveID(e.d) == backup && state["status"] == "switched" && state["lastSwitchTo"] == backup {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Fatal("ordinary automatic failover did not switch profiles")
		})
	}
}

func TestBalancedProfileAutomationLiveColdSwitch(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(map[bool]string{false: "reserve", true: "both"}[auto], func(t *testing.T) {
			f := newReserveRuntimeFixtureWithLinks(t, balancedAutomationLink(t, 11081), "trojan://synthetic@127.0.0.1:2#Backup")
			writeBalancedAutomation(t, f.e, auto, f.backup)
			f, monitor, decision := reserveSwitchFixtureFromRuntime(t, f)
			description := balancedReserveFixtureInterface(t, f, "")
			if decision.Guard.plan.node.ID != f.plan.node.ID || decision.Intent.To != f.backup {
				t.Fatal("reserve did not choose another complete profile")
			}
			if err := f.e.s.switchReserve(f.ctx, monitor, decision); err != nil {
				t.Fatal(err)
			}
			if ActiveID(f.e.d) != f.backup || monitor.binding == nil || monitor.binding.snapshot.Generation <= f.binding.snapshot.Generation {
				t.Fatal("fallback profile did not become the owned runtime")
			}
			if _, err := f.e.s.verifyReserveCommit(f.ctx, *monitor.binding, description); err != nil {
				t.Fatal(err)
			}
			if pending, err := reserve.TransactionPending(f.ctx, f.e.d.Root); err != nil || pending {
				t.Fatalf("profile switch transaction did not commit: %t %v", pending, err)
			}
		})
	}
}

func TestBalancedProfileAutomationRejectsEvidenceAfterSameTagEndpointChange(t *testing.T) {
	f := newReserveRuntimeFixtureWithLinks(t, balancedAutomationLink(t, 11081), "trojan://synthetic@127.0.0.1:2#Backup")
	prior := f.e.s.probeReserveRuntimeWith(f.ctx, f.binding, reserveVerifiedOutcome)
	if !prior.Verified {
		t.Fatal("fixture did not establish old evidence")
	}
	changed, err := ParseLink(balancedAutomationLink(t, 11083), f.plan.node.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRecord(f.e.d, changed); err != nil {
		t.Fatal(err)
	}
	probed := false
	stale := f.e.s.probeReserveRuntimeWith(f.ctx, f.binding, func(context.Context, reserve.ProbeTarget) reserve.ProbeOutcome {
		probed = true
		return reserve.ProbeOutcome{}
	})
	if stale.Verified || probed || f.process.RuntimeSnapshot() != f.binding.snapshot {
		t.Fatal("stale evidence survived a revision using the same outbound tag")
	}
	current, err := f.e.s.prepareReserveStockRuntime(f.ctx, f.plan.node.ID, f.plan.endpoint, false)
	if err != nil {
		t.Fatal(err)
	}
	if current.node.Fingerprint == f.plan.node.Fingerprint || current.configSHA == f.plan.configSHA {
		t.Fatal("same name masked the changed endpoint")
	}
}

func TestBalancedProfileAutomationRollbackRestoresGraph(t *testing.T) {
	f := newReserveRuntimeFixtureWithLinks(t, balancedAutomationLink(t, 11081), "trojan://synthetic@127.0.0.1:2#Backup")
	writeBalancedAutomation(t, f.e, true, f.backup)
	f, monitor, decision := reserveSwitchFixtureFromRuntime(t, f)
	before, err := os.ReadFile(autoSwitchFile(f.e.d))
	if err != nil {
		t.Fatal(err)
	}
	description := balancedReserveFixtureInterface(t, f, decision.Intent.To)
	if err := f.e.s.switchReserve(f.ctx, monitor, decision); !errors.Is(err, errReserveSwitchRolledBack) {
		t.Fatalf("managed profile rollback did not confirm the prior runtime: %v", err)
	}
	raw, err := os.ReadFile(f.e.d.Root.XrayConfig())
	if err != nil || !bytes.Equal(raw, f.plan.config) || ActiveID(f.e.d) != f.plan.node.ID {
		t.Fatalf("previous routing graph or active ID was lost: %v", err)
	}
	after, err := os.ReadFile(autoSwitchFile(f.e.d))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("automatic selection changed during rollback: %v", err)
	}
	if monitor.binding == nil || monitor.binding.snapshot.Generation <= f.binding.snapshot.Generation ||
		monitor.state.ActiveIdentity == f.binding.identity || len(monitor.state.Samples) != 0 || monitor.state.Pending != nil {
		t.Fatal("rollback retained old sample authority or missing runtime proof")
	}
	if _, err := f.e.s.verifyReserveCommit(f.ctx, *monitor.binding, description); err != nil {
		t.Fatal(err)
	}
}

func TestBalancedProfileMultiGroupColdSwitch(t *testing.T) {
	const primary = `{"remarks":"Multi-group fixture","outbounds":[{"protocol":"blackhole","tag":"drop"},
	{"tag":"vpn-a","protocol":"socks","settings":{"address":"127.0.0.1","port":1}},
	{"tag":"vpn-b","protocol":"socks","settings":{"address":"127.0.0.1","port":2}}],"routing":{"domainStrategy":"AsIs",
	"rules":[{"network":"tcp","port":"443","balancerTag":"first"},{"network":"udp","balancerTag":"second"}],
	"balancers":[{"tag":"first","selector":["vpn-a"],"strategy":{"type":"roundRobin"}},
	{"tag":"second","selector":["vpn-b"],"strategy":{"type":"roundRobin"}}]}}`
	const backup = "trojan://synthetic@127.0.0.1:2#Backup"
	for _, test := range []struct {
		name     string
		auto     bool
		rollback bool
	}{{"reserve", false, false}, {"reserve-with-autoselection", true, false}, {"rollback", true, true}} {
		t.Run(test.name, func(t *testing.T) {
			f := newReserveRuntimeFixtureWithLinks(t, primary, backup)
			writeBalancedAutomation(t, f.e, test.auto, f.backup)
			f, monitor, decision := reserveSwitchFixtureFromRuntime(t, f)
			reject := ""
			if test.rollback {
				reject = f.backup
			}
			description := balancedReserveFixtureInterface(t, f, reject)
			err := f.e.s.switchReserve(f.ctx, monitor, decision)
			active := f.backup
			if test.rollback {
				active = f.plan.node.ID
				if !errors.Is(err, errReserveSwitchRolledBack) {
					t.Fatalf("expected confirmed rollback, got %v", err)
				}
				raw, readErr := os.ReadFile(f.e.d.Root.XrayConfig())
				if readErr != nil || !bytes.Equal(raw, f.plan.config) || len(monitor.state.Samples) != 0 {
					t.Fatalf("rollback did not restore the multi-group bytes and invalidate old probes: %v", readErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if ActiveID(f.e.d) != active || monitor.binding == nil || monitor.binding.snapshot.Generation <= f.binding.snapshot.Generation {
				t.Fatal("result did not bind the intended profile and new generation")
			}
			if _, err := f.e.s.verifyReserveCommit(f.ctx, *monitor.binding, description); err != nil {
				t.Fatal(err)
			}
			if pending, err := reserve.TransactionPending(f.ctx, f.e.d.Root); pending || err != nil {
				t.Fatalf("unsettled switch transaction: %t %v", pending, err)
			}
		})
	}
}

func balancedReserveFixtureInterface(t *testing.T, f reserveRuntimeFixture, rejectActive string) string {
	t.Helper()
	description, err := f.e.s.modeInterfaceDescription(true)
	if err != nil {
		t.Fatal(err)
	}
	target := commitFixtureTarget(t, f)
	target.DescriptionLine = `    description "` + description + `"`
	verify := func(ctx context.Context, requested string) (compat.OwnedInterfaceTarget, error) {
		if !compat.FenceHeld(ctx) || requested != description {
			return compat.OwnedInterfaceTarget{}, errors.New("wrong owned interface label")
		}
		return target, nil
	}
	f.e.d.Svc.KeeneticVerifyInterfaceConfiguration = verify
	f.e.d.Svc.KeeneticVerifyInterfaceTarget = func(ctx context.Context, requested string) (compat.OwnedInterfaceTarget, error) {
		if rejectActive != "" && ActiveID(f.e.d) == rejectActive {
			return compat.OwnedInterfaceTarget{}, errors.New("fixture replacement readback failed")
		}
		return verify(ctx, requested)
	}
	return description
}
