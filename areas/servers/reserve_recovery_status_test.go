package servers

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/xray"
)

func TestRetainedReserveSwitchOffersRecovery(t *testing.T) {
	e := newEnv(t)
	guard, err := platform.TryLock(e.d.Root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	e.d.DaemonGuard = guard
	if err := e.d.Lock.ReconcileDaemonReserve(e.d.Root, guard, false, nil); err != nil {
		t.Fatal(err)
	}
	release, ok := e.d.Lock.TryAcquire("operations", compat.ReserveSwitchAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("reserve fence not acquired")
	}
	defer release()
	state := func() map[string]any {
		t.Helper()
		status, err := e.s.reserveStatus()
		if err != nil {
			t.Fatal(err)
		}
		return status.(map[string]any)
	}
	if state()["transactionRecoveryAvailable"] == true {
		t.Fatal("a running switch must not offer recovery")
	}
	if err := e.d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	if s := state(); s["transactionRecoveryAvailable"] != true || s["recoveryRequired"] != true {
		t.Fatal("retained reserve switch does not offer on-demand recovery", s)
	}
}

func TestReserveOnlineRecoveryPreservesTCPAndResumesQueue(t *testing.T) {
	for _, mode := range []string{"automatic", "manual", "foreign-receipt", "confirmed-rollback"} {
		t.Run(mode, func(t *testing.T) {
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodConnect || r.Host != "198.18.0.1:443" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = rw.WriteString("HTTP/1.1 200 Connection established\r\n\r\n")
				if rw.Flush() == nil {
					_, _ = io.Copy(conn, rw.Reader)
				}
			}))
			defer relay.Close()
			f := newReserveRuntimeFixtureWithCore(t, relay.URL+"#A", "trojan://pw@127.0.0.1:2#B", os.Getenv("BRORAY_RESERVE_TEST_LINK_CORE") == "1")
			reserveQueueAuthority(t, f)
			guardPath := f.e.d.Root.DaemonLock()
			// reserveQueueAuthority already owns the lock; use a single explicit
			// owner in this fixture, as the daemon does in production.
			if !f.e.d.DaemonGuard.Owns(guardPath) {
				t.Fatal("test fixture lacks daemon guard")
			}
			release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveSwitchAction, compat.ReserveOperationTarget)
			if !ok {
				t.Fatal("protect switch")
			}
			defer release()
			target := commitFixtureTarget(t, f)
			target.DescriptionLine = `    description "BROray - mix-auto"`
			f.e.d.Svc.KeeneticVerifyInterfaceTarget = func(context.Context, string) (compat.OwnedInterfaceTarget, error) { return target, nil }
			receiptPath := f.e.d.Path("config", "interface.json")
			receipt := []byte(`{"fixture":"owned-router-receipt"}`)
			if err := os.WriteFile(receiptPath, receipt, 0600); err != nil {
				t.Fatal(err)
			}
			prefs, err := readReservePreferencesBytes(reservePreferencesFile(f.e.d))
			if err != nil {
				t.Fatal(err)
			}
			next, err := f.e.s.prepareReserveRuntime(f.ctx, f.backup, f.plan.endpoint)
			if err != nil {
				t.Fatal(err)
			}
			j, err := reserve.OpenTransactionJournal(f.e.d.Root)
			if err != nil {
				t.Fatal(err)
			}
			id, err := j.Begin(f.ctx, reserve.TransactionFiles{Config: next.config, Preferences: prefs, Active: []byte(f.backup + "\n")}, reserve.TransactionIntent{
				Action: "switch", Authority: strings.Repeat("a", 64), InterfaceName: target.Name, Upstream: target.Upstream.String(),
				PreviousDescription: "BROray - mix-auto", NextDescription: "BROray - mix-auto", PreviousDescriptionLine: target.DescriptionLine,
				ReceiptSHA256: compat.SHA256Hex(receipt),
			})
			if err != nil {
				j.Close()
				t.Fatal(err)
			}
			record, err := j.Read(f.ctx)
			j.Close()
			if err != nil {
				t.Fatal(err)
			}
			if err := f.e.d.Lock.MarkPending(false); err != nil {
				t.Fatal(err)
			}
			if record.ID != id {
				t.Fatal("wrong fixture transaction")
			}
			proof := &reserveSwitchRecovery{record: record, previous: f.binding}
			f.e.s.reserveMon.recovery = proof
			if mode == "confirmed-rollback" {
				checkReserveRecoveryConfirmation(t, f, proof, next, target)
				return
			}
			stream, err := dialTestSOCKS(target.Upstream.String(), "198.18.0.1:443")
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			echo := func(value string) bool {
				_ = stream.SetDeadline(time.Now().Add(3 * time.Second))
				_, err := stream.Write([]byte(value))
				if err != nil {
					return false
				}
				got := make([]byte, len(value))
				_, err = io.ReadFull(stream, got)
				return err == nil && string(got) == value
			}
			if !echo("before recovery") {
				t.Fatal("initial TCP payload failed")
			}
			f.e.s.reserveRecoveryProbe = func(_ context.Context, b reserveActiveBinding) bool {
				return b.snapshot == f.binding.snapshot && echo("during recovery")
			}
			before := f.process.RuntimeSnapshot()
			if mode == "foreign-receipt" {
				if err := os.WriteFile(receiptPath, []byte(`{"changed":true}`), 0600); err != nil {
					t.Fatal(err)
				}
				if err := f.e.s.recoverReserveSwitch(f.ctx, false, ""); err == nil || !f.e.d.Lock.Busy() || !echo("after safe refusal") {
					t.Fatal("foreign receipt lost the fence or interrupted TCP", err)
				}
				if got := f.e.d.Queue.Journal().LastReserveEvent(); got != nil {
					t.Fatalf("refused recovery published an outcome: %+v", got)
				}
				return
			}
			checkReserveQueueRecovery(t, f, mode)
			last := f.e.d.Queue.Journal().LastReserveEvent()
			if last == nil || last.Kind != "recovery" || last.Outcome != "completed" ||
				last.Reason != "" || last.ServerID != "" {
				t.Fatalf("recovery invented a switch or lost its own outcome: %+v", last)
			}
			after, err := os.ReadFile(f.e.d.Root.XrayConfig())
			if err != nil || !bytes.Equal(f.plan.config, after) || before != f.process.RuntimeSnapshot() || !echo("after recovery") {
				t.Fatal("recovery changed the active configuration, child, or original TCP stream", err)
			}
			t.Log("One genuine Xray TCP connection echoed before, during and after recovery")
		})
	}
}

func checkReserveRecoveryConfirmation(t *testing.T, f reserveRuntimeFixture,
	proof *reserveSwitchRecovery, next reserveRuntimePlan, target compat.OwnedInterfaceTarget) {
	t.Helper()
	j, err := reserve.OpenTransactionJournal(f.e.d.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	before, err := f.process.ReplaceIfCurrent(f.ctx, f.binding.snapshot, func() error { return j.InstallConfig(f.ctx, proof.record.ID) })
	if err != nil {
		t.Fatal(err)
	}
	if err := j.InstallSelection(f.ctx, proof.record.ID); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		proof.next, err = f.e.s.observeReserveRuntime(f.ctx, next, nil)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || proof.next.snapshot != before {
		t.Fatal("replacement fixture not bound", err)
	}
	f.e.d.Svc.KeeneticVerifyInterfaceConfiguration = func(context.Context, string) (compat.OwnedInterfaceTarget, error) { return target, nil }
	f.e.d.Svc.XrayValidateConfig = func(ctx context.Context, cfg []byte) error {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, cfg, 0600); err != nil {
			return err
		}
		return xray.Test(ctx, f.e.d.Root.XrayBinary(), path)
	}
	f.e.s.reserveRecoveryProbe = func(context.Context, reserveActiveBinding) bool { return false }
	if err := f.e.s.recoverReserveSwitch(f.ctx, true, ""); err == nil || f.process.RuntimeSnapshot() != before {
		t.Fatal("automatic path interrupted an unconfirmed VPN", err)
	}
	response := func(body string) resp {
		return call(t, "POST", "/api/servers/reserve-recover.cgi", body, map[string]string{
			"Content-Type": "application/json", "X-BROray-Request": "operations", "Origin": "http://example.com",
		})
	}
	if r := response(`{}`); r.Code != 409 || errCode(r) != "RESERVE_RECOVERY_CONFIRM_RESTART" || !strings.Contains(r.Raw, proof.record.ID) {
		t.Fatal("missing explicit rollback consent response", r.Code, r.Raw)
	}
	if r := response(`{"confirmRestartFor":"` + strings.Repeat("0", 64) + `"}`); r.Code != 409 || f.process.RuntimeSnapshot() != before {
		t.Fatal("foreign consent changed the runtime", r.Code, r.Raw)
	}
	if r := response(`{"confirmRestartFor":"` + proof.record.ID + `"}`); r.Code != 200 {
		t.Fatal("confirmed rollback failed", r.Code, r.Raw)
	}
	if after := f.process.RuntimeSnapshot(); after.Generation != before.Generation+1 || !after.Running ||
		ActiveID(f.e.d) != f.plan.node.ID || f.e.d.Lock.Busy() {
		t.Fatal("expected one controlled replacement, previous profile and released queue", before, after)
	}
}

func checkReserveQueueRecovery(t *testing.T, f reserveRuntimeFixture, mode string) {
	t.Helper()
	c := f.e.d.Queue
	c.Define(compat.ActionSpec{Name: "dot:auto-check", Type: "dns_operation", Priority: map[string]int{"*": 5},
		Stages: []compat.Stage{{Name: "probe", Run: func(*compat.Task) error { return nil }}}})
	const refresh = compat.SourceRefreshAction
	c.Define(compat.ActionSpec{Name: refresh, Type: "subscription_update", Priority: map[string]int{"*": 4}, Stages: []compat.Stage{
		{Name: "fetch", Run: func(t *compat.Task) error { t.Set("payload", "prepared"); return nil }},
		{Name: "parse", Run: func(*compat.Task) error { return nil }},
		{Name: "apply", Global: true, Protected: true, Run: func(task *compat.Task) error {
			if task.Get("payload") != "prepared" {
				t.Error("prepared catalog was lost")
			}
			return nil
		}},
	}})
	sub, err := c.Enqueue(refresh, "source-a", "SUBSCRIPTION_AUTO", "revision-a")
	if err != nil {
		t.Fatal(err)
	}
	dns, err := c.Enqueue("dot:auto-check", "selected", "SCHEDULER", "revision-dns")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.e.d.Ctx)
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	defer func() { cancel(); <-done }()
	waitReq(t, f.e, dns.RequestID, "completed")
	if r, _ := c.Request(sub.RequestID); r.State != "running" || r.Stage != "apply" || !f.e.d.Lock.Busy() {
		t.Fatalf("subscription apply escaped retained owner: %+v", r)
	}
	post := func() resp {
		return call(t, "POST", "/api/servers/reserve-recover.cgi", `{}`, map[string]string{
			"Content-Type": "application/json", "X-BROray-Request": "operations", "Origin": "http://example.com",
		})
	}
	if mode == "automatic" {
		entered, proceed := make(chan struct{}), make(chan struct{})
		probe := f.e.s.reserveRecoveryProbe
		f.e.s.reserveRecoveryProbe = func(ctx context.Context, binding reserveActiveBinding) bool {
			close(entered)
			select {
			case <-ctx.Done():
				return false
			case <-proceed:
				return probe(ctx, binding)
			}
		}
		loopDone := make(chan struct{})
		go func() { defer close(loopDone); f.e.s.reserveLoop(ctx) }()
		defer func() { cancel(); <-loopDone }()
		select {
		case <-entered:
			result := post()
			close(proceed)
			if result.Code != http.StatusConflict || errCode(result) != "RESERVE_RECOVERY_IN_PROGRESS" {
				t.Fatal("manual call raced past the automatic guard", result.Code, result.Raw)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("automatic verification was not reached")
		}
	} else {
		installer, err := platform.TryLockNoFollow(f.e.d.Root.InstallerLock())
		if err != nil {
			t.Fatal(err)
		}
		blocked := post()
		if err := installer.Release(); err != nil {
			t.Fatal(err)
		}
		if blocked.Code != http.StatusConflict || !f.e.d.Lock.Busy() {
			t.Fatal("manual recovery bypassed the installer lock", blocked.Code, blocked.Raw)
		}
		r := post()
		if r.Code != http.StatusOK {
			t.Fatal("manual recovery endpoint failed", r.Code, r.Raw)
		}
	}
	waitReq(t, f.e, sub.RequestID, "completed")
	if pending, err := reserve.TransactionPending(f.ctx, f.e.d.Root); err != nil || pending {
		t.Fatal("recovery left the switch journal", err)
	}
	if again := post(); again.Code != http.StatusOK {
		t.Fatal("repeat recovery should be idle after success", again.Code, again.Raw)
	}
}
