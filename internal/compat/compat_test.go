package compat

import (
	"context"
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
)

func testDeps(t *testing.T) *Deps {
	root := platform.Root{Dir: t.TempDir()}
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := queuereceipts.InitializeFresh(root); err != nil {
		t.Fatal(err)
	}
	d := &Deps{Root: root, Log: log.New(io.Discard, "", 0), Ctx: context.Background(), Svc: &Services{}}
	d.Lock = NewGlobalLock(d.RunPath("global-operation.json"))
	d.Queue = NewCoordinator(d)
	return d
}

func TestRoutePolicyOperationUsesPublicRouteType(t *testing.T) {
	c := testDeps(t).Queue
	const action = "routes:geodata"
	const publicType = "route_operation"
	c.Define(ActionSpec{Name: action, Type: "route_policy", Stages: []Stage{{Name: "apply", Protected: true}}})
	if _, err := c.Enqueue(action, "policy", "SCHEDULER", "{}"); err != nil {
		t.Fatal(err)
	}
	if rows := c.QueueRows(); len(rows) != 1 || rows[0]["type"] != publicType {
		t.Errorf("queued Geo update type: %v", rows)
	}
	op := c.StartOperation("", "route_policy", action, "SCHEDULER", "protected", "")
	if row := op.Public(); row["type"] != publicType || row["cancelability"] != "protected" {
		t.Errorf("running Geo update type or protection: %v", row)
	}
	op.Finish(errors.New("GEODATA_VPN_CHECK_FAILED"))
	report := NewJournal(c.Journal().dir).ReportEvents()
	for _, event := range report["events"].([]map[string]any) {
		if event["operationType"] != publicType {
			t.Errorf("saved Geo event type: %v", event)
		}
	}
	if failures := report["failures"].([]map[string]any); len(failures) != 1 ||
		failures[0]["operationType"] != publicType || failures[0]["action"] != action {
		t.Errorf("Geo failure report lost the operation type or action: %v", failures)
	}
	if got := PublicType("unrecognized_type"); got != "unknown" {
		t.Errorf("unrecognized operation type was exposed: %q", got)
	}
}

func TestReserveMonitorRepeatedFailuresKeepOtherCauses(t *testing.T) {
	c := testDeps(t).Queue
	const repeated = "RESERVE_MONITOR_CONFIG_UNREADABLE"
	const other = "RESERVE_MONITOR_ENDPOINT_MISSING"
	record := func(action, phase, cause string) any {
		op := c.StartOperation("", "server_operation", action, "SCHEDULER", "protected", "")
		op.Phase(phase)
		id := op.Public()["operationId"]
		if id == nil {
			t.Fatal("fixture operation has no public identity")
		}
		op.Finish(errors.New(cause))
		return id
	}
	record(ReserveSwitchAction, "checking", other)
	first := record(ReserveSwitchAction, "checking", repeated)
	record("routes:geodata", "committing", "GEODATA_VPN_CHECK_FAILED")
	var last any
	for i := 1; i < 32; i++ {
		last = record(ReserveSwitchAction, "checking", repeated)
	}
	failures := NewJournal(c.Journal().dir).ReportEvents()["failures"].([]map[string]any)
	if len(failures) != 3 || failures[0]["errorCode"] != repeated || failures[0]["repeatCount"] != 32 ||
		failures[0]["firstOperationId"] != first || failures[0]["operationId"] != last || failures[0]["firstFailedAt"] == nil ||
		failures[1]["errorCode"] != "GEODATA_VPN_CHECK_FAILED" || failures[2]["errorCode"] != other {
		t.Fatalf("repeated reserve failures hid other causes: %d rows", len(failures))
	}
}

func TestGlobalLockPending(t *testing.T) {
	d := testDeps(t)
	rel, ok := d.Lock.TryAcquire("routes", "export", "netflix")
	if !ok {
		t.Fatal("acquire")
	}
	if _, ok := d.Lock.TryAcquire("dot", "dot:apply", "dns-over-tls"); ok {
		t.Fatal("second acquire must fail")
	}
	d.Lock.MarkPending(true)
	rel()
	if !d.Lock.Busy() {
		t.Fatal("pending fence must survive release")
	}
	// restart restores the pending fence
	g2 := NewGlobalLock(d.RunPath("global-operation.json"))
	if h, ok := g2.Current(); !ok || !h.Pending || h.BundleID != "netflix" {
		t.Fatalf("pending not restored: %+v %v", h, ok)
	}
	rel2, ok := d.Lock.TakePending("routes", "netflix", "resume")
	if !ok {
		t.Fatal("take pending")
	}
	rel2()
	if d.Lock.Busy() {
		t.Fatal("must be free")
	}
}

func TestQueueStagesCoalesceCancel(t *testing.T) {
	d := testDeps(t)
	q := d.Queue
	gate := make(chan struct{})
	var ran []string
	q.Define(ActionSpec{Name: "servers:quality", Type: "server_operation", Priority: map[string]int{"USER": 2, "SERVER_CHECK_AUTO": 3},
		Stages: []Stage{
			{Name: "probe", Phase: "checking", Run: func(t *Task) error { <-gate; ran = append(ran, "probe:"+t.Target); t.Set("x", 1); return nil }},
			{Name: "apply", Phase: "committing", Protected: true, Global: true, Run: func(t *Task) error {
				if t.Get("x") != 1 {
					return errors.New("BAD: lost data")
				}
				ran = append(ran, "apply:"+t.Target)
				t.Result("Проверено", "")
				return nil
			}},
		}})
	n1, n2, n3 := RandHex(16), RandHex(16), RandHex(16)
	r1, co, err := q.Submit("servers:quality", "a", "USER", "ctx", n1)
	if err != nil || co || r1.RequestID != "q-"+n1 {
		t.Fatal(err, co)
	}
	r2, co, _ := q.Submit("servers:quality", "a", "USER", "ctx", n2)
	if !co || r2.RequestID != r1.RequestID {
		t.Fatal("must coalesce")
	}
	if _, _, err := q.Submit("servers:quality", "b", "USER", "ctx", n1); err == nil {
		t.Fatal("nonce reuse with other input must fail")
	}
	r3, _, _ := q.Submit("servers:quality", "c", "USER", "ctx", n3)
	if _, err := q.CancelRequest(r3.RequestID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)
	close(gate)
	deadline := time.Now().Add(3 * time.Second)
	for {
		r, _ := q.Request(r1.RequestID)
		if r.State == "completed" {
			if r.Message != "Проверено" {
				t.Fatal(r.Message)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not completed: %+v", r)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(ran) != 2 || ran[0] != "probe:a" || ran[1] != "apply:a" {
		t.Fatal(ran)
	}
	if r, _ := q.Lookup(n3); r.State != "cancelled" {
		t.Fatal(r.State)
	}
	snap := q.Snapshot()
	if snap["complete"] != true || len(snap["queue"].([]map[string]any)) != 2 || len(snap["operations"].([]map[string]any)) != 1 {
		t.Fatalf("%v", snap)
	}
	if ev := q.Journal().Events()["events"].([]map[string]any); len(ev) < 3 {
		t.Fatal(len(ev))
	}
}

func TestStamp(t *testing.T) {
	loc := time.FixedZone("MSK", 3*3600)
	if s := Stamp(time.Date(2026, 11, 2, 12, 0, 0, 0, loc)); s != "2026-11-02T12:00:00+0300" {
		t.Fatal(s)
	}
	b, _ := Canonical(map[string]any{"b": 1, "a": []any{"<x>", 2.5}})
	if string(b) != "{\"a\":[\"<x>\",2.5],\"b\":1}\n" {
		t.Fatal(string(b))
	}
}
