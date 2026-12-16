package servers

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
	mxray "github.com/BROadmin/broray/modules/xray"
)

func TestBalancedPendingSourceRefusesUnverifiedCore(t *testing.T) {
	previous := balancedPendingSource(t, "A")
	candidate := balancedPendingSource(t, "B")
	f, _ := reserveModeQueueFromRuntime(t, newReserveRuntimeFixtureWithLinks(t, previous, candidate))
	f.e.d.Svc.KeeneticPreviewOrdinaryDescription = func(name string) (string, error) {
		return "BROray - " + name, nil
	}
	version, err := mxray.Version(f.ctx, f.e.d.Root.XrayBinary())
	if err != nil || version != "26.10.31" {
		t.Fatalf("the pinned unverified Xray fixture is required: %q, %v", version, err)
	}
	endpoint := commitFixtureTarget(t, f).Upstream
	stream := openBalancedPendingFlows(t, endpoint)
	if tcp, udp := stream.Markers(t); tcp != "A" || udp != "A" {
		t.Fatalf("previous exit before refresh: TCP=%q UDP=%q", tcp, udp)
	}

	id := f.plan.node.ID
	active, err := ReadRecord(f.e.d, id)
	if err != nil {
		t.Fatal(err)
	}
	source := map[string]any{"type": "subscription", "subscriptionId": "refresh-source"}
	active["source"] = source
	if err := WriteRecord(f.e.d, active); err != nil {
		t.Fatal(err)
	}
	oldRecord := readBalancedPendingFile(t, RecordPath(f.e.d, id))
	next, err := ParseLink(candidate, id, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRecord(f.e.d, next); err != nil {
		t.Fatal(err)
	}
	nextRecord := readBalancedPendingFile(t, RecordPath(f.e.d, id))
	configPath := f.e.d.Root.XrayConfig()
	oldConfig := readBalancedPendingFile(t, configPath)
	oldSnapshot := f.process.RuntimeSnapshot()
	beforePrefs := readBalancedPendingFile(t, reservePreferencesFile(f.e.d))
	var probed []string
	err = f.e.s.applyPendingSourceProfile(f.ctx, compat.SourceProfileApply{
		SourceID: "refresh-source", ServerID: id, PreviousName: "A", ConfigSHA256: compat.SHA256Hex(oldConfig),
		CandidateSHA256: compat.SHA256Hex(nextRecord), PreviousRecord: oldRecord,
	}, nil, func(ctx context.Context, target reserve.ProbeTarget) reserve.ProbeOutcome {
		started := time.Now()
		proof, err := reserve.VerifyProbeTarget(target)
		if err != nil {
			t.Fatal(err)
		}
		exit, err := reserveHotPayload(ctx, target.Endpoint)
		if err != nil {
			t.Fatal(err)
		}
		probed = append(probed, exit)
		return reserve.ProbeOutcome{Verdict: "healthy", Identity: proof, StartedAt: started, FinishedAt: time.Now()}
	})
	var apiError *cgi.APIError
	if !errors.As(err, &apiError) || apiError.Code != "XRAY_PROFILE_CORE_UNVERIFIED" {
		if err == nil {
			fresh := openBalancedPendingFlows(t, endpoint)
			tcp, udp := fresh.Markers(t)
			t.Logf("UNVERIFIED_CORE_ACCEPTED version=%s tcp=%s udp=%s probe=%v", version, tcp, udp, probed)
		}
		t.Fatalf("expected the managed-core guard, got %v", err)
	}
	if len(probed) != 0 || f.process.RuntimeSnapshot() != oldSnapshot || ActiveID(f.e.d) != id ||
		!bytes.Equal(readBalancedPendingFile(t, configPath), oldConfig) ||
		!bytes.Equal(readBalancedPendingFile(t, reservePreferencesFile(f.e.d)), beforePrefs) ||
		!bytes.Equal(readBalancedPendingFile(t, RecordPath(f.e.d, id)), nextRecord) {
		t.Fatal("blocked refresh changed the active runtime or staged catalog")
	}
	if pending, err := reserve.TransactionPending(f.ctx, f.e.d.Root); pending || err != nil {
		t.Fatalf("blocked refresh left a transaction: %t %v", pending, err)
	}
	if tcp, udp := stream.Markers(t); tcp != "A" || udp != "A" {
		t.Fatalf("established connections changed exit: TCP=%q UDP=%q", tcp, udp)
	}
	fresh := openBalancedPendingFlows(t, endpoint)
	if tcp, udp := fresh.Markers(t); tcp != "A" || udp != "A" {
		t.Fatalf("new connections changed exit: TCP=%q UDP=%q", tcp, udp)
	}
	t.Logf("UNVERIFIED_CORE_REFUSED version=%s old_tcp=A old_udp=A new_tcp=A new_udp=A", version)
}
