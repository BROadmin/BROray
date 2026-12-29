package compat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
)

// Coordinator is the 3.x background-operations coordinator
// (lib/operation-coordinator.sh + lib/operation-scheduling.sh) in one
// process: a priority queue of requests (servers checks, failover,
// subscription refreshes, DoT auto-check), each executed as a sequence of
// stages by one worker, plus the registry of running and finished
// operations shown on the BROray page (operations panel).
//
// Queue policy (operation-scheduling.sh:5-18): priority by action+source,
// limit 64 queued, last 128 receipts kept, coalescing of identical live
// requests, nonce idempotency, automation pause for non-USER sources.
type Coordinator struct {
	d    *Deps
	mu   sync.Mutex
	spec map[string]ActionSpec
	seq  int64

	live            []*Request          // queued + running, in submit order
	byNonce         map[string]*Request // nonce → request (live or receipt)
	receipts        []*Request          // finished, newest last, ≤128
	reserveReceipts *reserveReceiptStore

	ops    []*Operation // running + finished (≤128 finished kept)
	paused bool

	journal  *Journal
	wake     chan struct{}
	workerUp bool
	running  *Request
	cancel   context.CancelFunc // of the running stage, if cooperative
}

// Stage is one step of a queued action.
type Stage struct {
	Name      string // public stage: checking|verify|probe|fetch|parse|apply|activate
	Phase     string // operation phase while running: checking|fetching|parsing|committing|switching|working|waiting
	Protected bool   // not cancelable (3.x "protected")
	Global    bool   // holds the global operation fence while running
	Run       func(t *Task) error
}

// ActionSpec defines a queue action ("servers:quality", "subscriptions:refresh", …).
type ActionSpec struct {
	Name     string
	Type     string         // public operation type: server_operation, subscription_update, auto_switch, dns_operation, …
	Priority map[string]int // by source; "*" = default
	Stages   []Stage
}

// Task is the execution context of one request.
type Task struct {
	Ctx       context.Context
	RequestID string
	Action    string
	Target    string
	Source    string
	Context   string
	Op        *Operation
	data      map[string]any
	req       *Request
	c         *Coordinator
	workerCtx context.Context
}

// Set / Get carry data from one stage to the next.
func (t *Task) Set(k string, v any) { t.data[k] = v }
func (t *Task) Get(k string) any    { return t.data[k] }

// Result records the user-visible result message and error code of the request.
func (t *Task) Result(message, errorCode string) {
	t.c.mu.Lock()
	t.req.Message, t.req.ErrorCode = message, errorCode
	t.c.mu.Unlock()
}

// Request is one queue item / receipt.
type Request queuereceipts.RequestRecord

// QueueError carries a coordinator error code (D-shape {"ok":false,"errorCode":…}).
type QueueError struct{ Code string }

func (e *QueueError) Error() string { return e.Code }

// HTTPStatus maps a coordinator error code like api/operations/common.sh:100-116.
func (e *QueueError) HTTPStatus() int {
	switch e.Code {
	case "OPERATION_BUSY", "DOMAIN_OPERATION_BUSY", "CANCEL_NOT_SUPPORTED", "RECOVERY_BLOCKED":
		return 409
	case "REQUEST_UNCONFIRMED":
		return 404
	}
	return 503
}

const (
	queueLimit   = 64
	receiptLimit = 128
)

var nonceRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func NewCoordinator(d *Deps) *Coordinator {
	c := &Coordinator{d: d, spec: map[string]ActionSpec{}, byNonce: map[string]*Request{}, wake: make(chan struct{}, 1)}
	c.journal = NewJournal(d.Path("state", "operation-events"))
	c.reserveReceipts = newReserveReceiptStore(d.Root)
	if c.reserveReceipts.err == nil {
		for _, r := range c.reserveReceipts.rows {
			c.receipts = append(c.receipts, r)
			if r.Seq > c.seq {
				c.seq = r.Seq
			}
		}
		for nonce, r := range c.reserveReceipts.aliases {
			c.byNonce[nonce] = r
		}
	}
	var a struct {
		Paused *bool `json:"paused"`
	}
	path := c.automationFile()
	if err := ReadJSON(path, &a); err == nil {
		c.paused = a.Paused == nil || *a.Paused || platform.SyncDir(filepath.Dir(path)) != nil
	} else if !errors.Is(err, os.ErrNotExist) {
		c.paused = true
	}
	return c
}

func (c *Coordinator) automationFile() string { return c.d.Path("state", "background-automation.json") }

// Journal returns the operation event journal.
func (c *Coordinator) Journal() *Journal { return c.journal }

// Define registers an action. Call from an area Setup.
func (c *Coordinator) Define(s ActionSpec) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spec[s.Name] = s
}

func (s ActionSpec) priority(source string) int {
	if p, ok := s.Priority[source]; ok {
		return p
	}
	if p, ok := s.Priority["*"]; ok {
		return p
	}
	return 5
}

// Receipt is the public queue receipt (operation-scheduling.sh:115-126).
func (r *Request) Receipt(coalesced bool) map[string]any {
	out := map[string]any{"ok": true, "requestId": r.RequestID, "state": r.State, "priority": r.Priority, "coalesced": coalesced}
	if r.ErrorCode == reserveOutcomeUnknown {
		out["reason"], out["message"], out["errorCode"] = "request_outcome_unconfirmed", r.Message, r.ErrorCode
	}
	if r.ErrorCode == "OPERATION_TIMEOUT" || r.ErrorCode == "QUEUE_WAIT_TIMEOUT" {
		out["reason"], out["message"], out["errorCode"] = r.WaitReason, r.Message, r.ErrorCode
	}
	return out
}

// Submit enqueues a request (queue-submit). nonce: 32 lowercase hex.
func (c *Coordinator) Submit(action, target, source, context, nonce string) (*Request, bool, error) {
	if !nonceRe.MatchString(nonce) {
		return nil, false, &QueueError{"REQUEST_MISMATCH"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.spec[action]
	if !ok {
		return nil, false, &QueueError{"INVALID_QUEUE_ACTION"}
	}
	hash := SHA256Hex([]byte(action + "\n" + target + "\n" + source + "\n" + context))
	if r, ok := c.byNonce[nonce]; ok {
		if r.InputHash != hash {
			return nil, false, &QueueError{"REQUEST_MISMATCH"}
		}
		cp := *r // a copy: the worker mutates the live request
		return &cp, r.Nonce != nonce, nil
	}
	if c.reserveReceipts.err == nil {
		if r := c.reserveReceipts.aliases[nonce]; r != nil {
			if r.InputHash != hash {
				return nil, false, &QueueError{"REQUEST_MISMATCH"}
			}
			cp := *r
			return &cp, r.Nonce != nonce, nil
		}
	}
	if source == "USER" && reserveQueueAction(action) && c.reserveReceipts.err != nil {
		return nil, false, &QueueError{"STATE_UNAVAILABLE"}
	}
	if source == "USER" && reserveQueueAction(action) {
		c.resolveReceiptRetentionLocked()
	}
	for _, r := range c.live {
		if r.InputHash == hash {
			if durableReserveRequest(r) {
				if err := c.reserveReceipts.remember(r, nonce); err != nil {
					return nil, false, &QueueError{"STATE_UNAVAILABLE"}
				}
			}
			c.byNonce[nonce] = r
			cp := *r // a copy: the worker mutates the live request
			return &cp, true, nil
		}
	}
	queued := 0
	for _, r := range c.live {
		if r.State == "queued" {
			queued++
		}
	}
	if queued >= queueLimit {
		return nil, false, &QueueError{"QUEUE_FULL"}
	}
	c.seq++
	r := &Request{RequestID: "q-" + nonce, Nonce: nonce, Action: action, Target: target, Source: source, Context: context,
		InputHash: hash, Priority: s.priority(source), Seq: c.seq, State: "queued", SubmittedAt: time.Now()}
	if len(s.Stages) > 0 {
		r.Stage = s.Stages[0].Name
	}
	if durableReserveRequest(r) {
		if err := c.reserveReceipts.remember(r, nonce); err != nil {
			return nil, false, &QueueError{"STATE_UNAVAILABLE"}
		}
	}
	c.live = append(c.live, r)
	c.byNonce[nonce] = r
	c.kick()
	cp := *r // a copy: the worker mutates the live request
	return &cp, false, nil
}

// Enqueue is Submit for internal (automatic) sources with a fresh nonce.
// It reuses a live request with the same input (3.x reuses queued/running).
func (c *Coordinator) Enqueue(action, target, source, context string) (*Request, error) {
	r, _, err := c.Submit(action, target, source, context, RandHex(16))
	return r, err
}

// Lookup returns a request by nonce (queue-lookup).
func (c *Coordinator) Lookup(nonce string) (*Request, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.byNonce[nonce]
	if !ok && c.reserveReceipts.err == nil {
		r = c.reserveReceipts.aliases[nonce]
		ok = r != nil
	}
	if !ok {
		return nil, false
	}
	cp := *r
	return &cp, true
}

// FindLive returns a live (queued/running) request for action+target, if any.
func (c *Coordinator) FindLive(action, target string) (*Request, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.live {
		if r.Action == action && r.Target == target {
			cp := *r
			return &cp, true
		}
	}
	return nil, false
}

// Request returns a copy of a request (live or receipt) by id.
func (c *Coordinator) Request(id string) (*Request, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.live {
		if r.RequestID == id {
			cp := *r
			return &cp, true
		}
	}
	for _, r := range c.receipts {
		if r.RequestID == id {
			cp := *r
			return &cp, true
		}
	}
	return nil, false
}

// CancelRequest cancels a queued request (ops_queue_cancel).
func (c *Coordinator) CancelRequest(id string) (*Request, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, r := range c.live {
		if r.RequestID != id {
			continue
		}
		if r.State == "running" {
			return nil, &QueueError{"OPERATION_BUSY"}
		}
		r.State, r.FinishedAt, r.Stage = "cancelled", time.Now(), "finished"
		c.live = append(c.live[:i], c.live[i+1:]...)
		if err := c.addReceiptLocked(r); err != nil {
			return nil, &QueueError{reserveOutcomeUnknown}
		}
		cp := *r
		return &cp, nil
	}
	for _, r := range c.receipts {
		if r.RequestID == id {
			if r.ErrorCode == reserveOutcomeUnknown {
				return nil, &QueueError{reserveOutcomeUnknown}
			}
			if r.State == "cancelled" {
				cp := *r
				return &cp, nil
			}
		}
	}
	return nil, &QueueError{"REQUEST_UNCONFIRMED"}
}

func (c *Coordinator) addReceiptLocked(r *Request) error {
	var persistErr error
	if durableReserveRequest(r) {
		c.resolveReceiptRetentionLocked()
		if err := c.reserveReceipts.remember(r, r.Nonce); err != nil {
			persistErr = fmt.Errorf("%s: %w", reserveOutcomeUnknown, err)
			if r.ErrorCode != "RESERVE_TRANSACTION_RECOVERY_REQUIRED" && r.ErrorCode != "RESERVE_RECEIPTS_UNCONFIRMED" {
				r.State, r.ErrorCode, r.WaitReason = "failed", reserveOutcomeUnknown, "request_outcome_unconfirmed"
				r.Message = "Результат не удалось записать на диск. Проверьте текущее состояние резервирования и сохраните диагностику."
			}
		}
	}
	c.receipts = append(c.receipts, r)
	if len(c.receipts) > receiptLimit {
		drop := c.receipts[0]
		c.receipts = c.receipts[1:]
		for n, x := range c.byNonce {
			if x == drop {
				delete(c.byNonce, n)
			}
		}
	}
	return persistErr
}

// Paused reports the automation pause flag.
func (c *Coordinator) Paused() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.paused }

// SetPaused writes background-automation.json {schemaVersion:1,paused,updatedAt}.
func (c *Coordinator) SetPaused(p bool) error {
	return c.setPaused(p, WriteJSON, platform.SyncDir)
}

type automationRecord struct {
	SchemaVersion int    `json:"schemaVersion"`
	Paused        *bool  `json:"paused"`
	UpdatedAt     string `json:"updatedAt"`
}

func (c *Coordinator) setPaused(p bool, write func(string, any) error, syncDir func(string) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := c.automationFile()
	record := automationRecord{1, &p, StampUTC(time.Now())}
	if err := write(path, record); err != nil {
		var uncertain *platform.AtomicDirectorySyncError
		if !errors.As(err, &uncertain) {
			return err
		}
		var observed automationRecord
		if ReadJSON(path, &observed) != nil || observed.SchemaVersion != record.SchemaVersion ||
			observed.Paused == nil || *observed.Paused != p || observed.UpdatedAt != record.UpdatedAt ||
			syncDir(filepath.Dir(path)) != nil {
			// A paused in-memory state protects pending automatic work
			// until the operator can persist a confirmed choice.
			c.paused = true
			return &QueueError{"AUTOMATION_SAVE_UNCONFIRMED"}
		}
	}
	c.paused = p
	c.kick()
	return nil
}

func (c *Coordinator) kick() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// reasonLocked implements operation-scheduling.sh:208-223.
func (c *Coordinator) reasonLocked(r *Request) any {
	if r.ErrorCode == reserveOutcomeUnknown {
		return "request_outcome_unconfirmed"
	}
	if r.WaitReason != "" {
		return r.WaitReason
	}
	if r.State != "queued" {
		return nil
	}
	if c.paused && r.Source != "USER" {
		return "automation_paused"
	}
	if r.Priority >= 2 {
		for _, x := range c.live {
			if x != r && x.Priority < 2 && (!c.paused || x.Source == "USER" || x.State == "running") {
				return "active_connection"
			}
		}
	}
	return "awaiting_resource"
}

// QueueRows is queue_public for live requests + finished receipts, sorted
// by priority, sequence.
func (c *Coordinator) QueueRows() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	var all []*Request
	all = append(all, c.live...)
	all = append(all, c.receipts...)
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Priority != all[j].Priority {
			return all[i].Priority < all[j].Priority
		}
		return all[i].Seq < all[j].Seq
	})
	rows := make([]map[string]any, 0, len(all))
	for _, r := range all {
		typ := PublicType(r.Action)
		if s, ok := c.spec[r.Action]; ok && typ == "unknown" {
			typ = PublicType(s.Type)
		}
		var op any
		if r.State == "running" && r.OperationID != "" {
			op = PublicOperationID(r.OperationID)
		}
		stage := r.Stage
		if r.State != "queued" && r.State != "running" {
			stage = "finished"
		}
		var prio any
		if r.Priority >= 0 && r.Priority <= 5 {
			prio = r.Priority
		}
		row := map[string]any{"requestId": PublicRequestID(r.RequestID), "priority": prio, "type": typ, "source": PublicSource(r.Source),
			"stage":       enumOr(stage, "unknown", "checking", "verify", "probe", "fetch", "parse", "apply", "activate", "finished"),
			"state":       enumOr(r.State, "unknown", "queued", "running", "completed", "cancelled", "failed"),
			"operationId": op, "reason": c.reasonLocked(r)}
		if r.Message != "" {
			row["message"] = r.Message // 3.x JS shows result.message for terminal rows
		}
		if r.ErrorCode == "OPERATION_TIMEOUT" || r.ErrorCode == "QUEUE_WAIT_TIMEOUT" {
			row["errorCode"] = r.ErrorCode
		}
		rows = append(rows, row)
	}
	return rows
}

// WorkerRunning reports whether Run is active (diagnostics report).
func (c *Coordinator) WorkerRunning() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.workerUp }

func (c *Coordinator) HasLiveWork() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.live) > 0
}

// Run starts the worker; it returns when ctx ends.
func (c *Coordinator) Run(ctx context.Context) {
	c.mu.Lock()
	c.workerUp = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.workerUp = false; c.mu.Unlock() }()
	// Requests still in the queue must expire even when a running stage is
	// waiting for its cancellation and rollback to finish.
	go c.expireWaitingRequests(ctx)
	for {
		if ctx.Err() != nil {
			return
		}
		r, s, op := c.next()
		if r == nil {
			select {
			case <-ctx.Done():
				return
			case <-c.wake:
			case <-time.After(5 * time.Second):
			}
			continue
		}
		c.execute(ctx, r, s, op)
	}
}

func (c *Coordinator) next() (*Request, ActionSpec, *Operation) {
	c.mu.Lock()
	c.expireQueuedLocked(time.Now())
	var best *Request
	for _, r := range c.live {
		if r.State != "queued" || (c.paused && r.Source != "USER") {
			continue
		}
		if best == nil || r.Priority < best.Priority || (r.Priority == best.Priority && r.Seq < best.Seq) {
			best = r
		}
	}
	if best == nil {
		c.mu.Unlock()
		return nil, ActionSpec{}, nil
	}
	spec, op := c.startRequestLocked(best, "cooperative")
	c.mu.Unlock()
	c.journal.Append(op, "started", "pending", "")
	return best, spec, op
}

func (c *Coordinator) startRequestLocked(r *Request, cancelability string) (ActionSpec, *Operation) {
	spec := c.spec[r.Action]
	r.OperationID = "op-" + r.RequestID // op-q-<32hex>
	op := c.startOperationLocked(r.OperationID, spec.Type, r.Action, r.Source, cancelability, r.RequestID)
	r.State = "running"
	c.running = r
	return spec, op
}

const ReserveReadinessAction = "servers:reserve-readiness"

// RunPendingReserveMonitor gives a due monitor one turn at a safe boundary
// between independent probes on this worker.
func (t *Task) RunPendingReserveMonitor() (bool, error) {
	readiness := t.Action == ReserveReadinessAction && (t.Source == "USER" || t.Source == "SCHEDULER")
	if !t.isQualityBatch() && !readiness {
		return false, nil
	}
	return t.runPendingServerRequest(ReserveSwitchAction, "RESERVE_MONITOR", "protected")
}

// RunPendingOrdinarySwitch checks the active connection and admits any
// switch it requests before the batch starts its next independent probe.
func (t *Task) RunPendingOrdinarySwitch() (bool, error) {
	if !t.isQualityBatch() {
		return false, nil
	}
	checked, err := t.runPendingServerRequest("servers:active-health", "AUTO_SWITCH", "cooperative")
	if err != nil {
		return checked, err
	}
	switched, err := t.runPendingServerRequest("servers:failover", "AUTO_SWITCH", "cooperative")
	return checked || switched, err
}

func (t *Task) isQualityBatch() bool {
	return t.Action == "servers:quality" && t.Target == "all" && (t.Source == "SERVER_CHECK_AUTO" || t.Source == "USER")
}

func (t *Task) runPendingServerRequest(action, source, cancelability string) (bool, error) {
	c := t.c
	if c.d.Lock.Busy() {
		return false, nil
	}
	c.mu.Lock()
	if c.running != t.req || c.paused || t.Ctx.Err() != nil || t.Op.CancelRequested() {
		c.mu.Unlock()
		return false, nil
	}
	var next *Request
	for _, r := range c.live {
		if r.State == "queued" && r.Action == action && r.Source == source && r.Priority < t.req.Priority {
			next = r
			break
		}
	}
	if next == nil {
		c.mu.Unlock()
		return false, nil
	}
	parentCancel := c.cancel
	spec, op := c.startRequestLocked(next, cancelability)
	c.cancel = nil
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running, c.cancel = t.req, parentCancel
		c.mu.Unlock()
		if t.Op.CancelRequested() && parentCancel != nil {
			parentCancel()
		}
	}()

	t.Op.Phase("waiting")
	defer t.Op.Phase("checking")
	c.journal.Append(op, "started", "pending", "")
	// The nested request owns its own receipt and any protected fence.
	// A failed check by itself does not invalidate the batch's results.
	err := c.execute(t.workerCtx, next, spec, op)
	if errors.Is(err, ErrReserveTransactionPending) || c.d.Lock.Ambiguous() {
		return true, errors.Join(ErrReserveTransactionPending, err)
	}
	return true, nil
}

func (c *Coordinator) execute(ctx context.Context, r *Request, s ActionSpec, op *Operation) error {
	budget, endBudget := context.WithTimeout(ctx, operationBudget(r.Action))
	defer endBudget()
	stopStatus := context.AfterFunc(budget, func() {
		if !errors.Is(budget.Err(), context.DeadlineExceeded) {
			return
		}
		c.mu.Lock()
		executing := r.State == "running" && r.WaitReason != "reserve_recovery_required"
		if executing {
			r.WaitReason = "deadline_cleanup"
		}
		c.mu.Unlock()
		if executing {
			op.Phase("recovering")
		}
	})
	defer stopStatus()
	t := &Task{RequestID: r.RequestID, Action: r.Action, Target: r.Target, Source: r.Source, Context: r.Context,
		Op: op, data: map[string]any{}, req: r, c: c, workerCtx: budget}
	var err error
	usesReserve := reserveQueueAction(r.Action)
	if usesReserve && !validReserveQueueShape(r, s) {
		err = errors.New("INVALID_QUEUE_ACTION: invalid protected reserve stage contract")
	}
	for _, st := range s.Stages {
		isReserve := usesReserve && (r.Action != SourceRefreshAction || st.Name == "apply")
		if err != nil {
			break
		}
		if err = budget.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				err = errOperationTimeout
			}
			break
		}
		c.mu.Lock()
		err = c.checkReserveReceiptLocked(r)
		r.Stage = st.Name
		c.mu.Unlock()
		if err != nil {
			break
		}
		op.SetCancelability(map[bool]string{true: "protected", false: "cooperative"}[st.Protected])
		// A cancellation accepted after operation registration but before this
		// stage began must not be lost or allow the next stage to start.
		if op.CancelRequested() {
			err = errCancelled
			break
		}
		if st.Phase != "" {
			op.Phase(st.Phase)
		}
		sctx, cancel := context.WithCancel(budget)
		if !st.Protected {
			c.bindCooperativeCancel(op, cancel)
		}
		var release Release
		if st.Global {
			op.Phase("waiting")
			target := r.Target
			if isReserve {
				target = ReserveOperationTarget
			}
			wait, stopWaiting := context.WithTimeout(sctx, globalFenceWaitBudget)
			release, err = c.acquireWithReserveObservations(wait, sctx, t, target)
			stopWaiting()
			if errors.Is(err, context.DeadlineExceeded) {
				err = errQueueWaitTimeout
			}
			if err == nil && st.Phase != "" {
				op.Phase(st.Phase)
			}
		}
		var reserveToken uint64
		if err == nil && isReserve {
			reserveToken, err = c.d.Lock.reserveQueueOwner(r.Action, 0)
			if err == nil {
				pending, checkErr := c.reserveQueuePending(sctx)
				if pending || checkErr != nil {
					err = errors.Join(ErrReserveTransactionPending, checkErr)
				}
			}
		}
		if err == nil {
			t.Ctx = sctx
			if isReserve {
				t.Ctx = WithFence(sctx)
			}
			err = safeRun(st.Run, t)
			if err != nil && errors.Is(sctx.Err(), context.DeadlineExceeded) && !errors.Is(err, ErrReserveTransactionPending) {
				err = errors.Join(errOperationTimeout, err)
			}
		}
		if release != nil {
			if isReserve && reserveToken != 0 {
				err = c.finishReserveQueue(sctx, r.Action, reserveToken, err)
			}
			release()
		}
		c.mu.Lock()
		c.cancel = nil
		c.mu.Unlock()
		cancelled := errors.Is(sctx.Err(), context.Canceled) && budget.Err() == nil
		cancel()
		if cancelled && err != nil && !errors.Is(err, ErrReserveTransactionPending) {
			err = errCancelled
		}
		if err != nil {
			break
		}
	}
	c.mu.Lock()
	switch {
	case err == nil:
		r.State = "completed"
	case errors.Is(err, ErrReserveTransactionPending):
		r.State, r.ErrorCode = "failed", "RESERVE_TRANSACTION_RECOVERY_REQUIRED"
		r.Message = "Операция резервирования не завершена. Требуется восстановление перед следующими изменениями."
	case errors.Is(err, errQueueWaitTimeout):
		r.State, r.ErrorCode, r.Message = "failed", "QUEUE_WAIT_TIMEOUT", queueWaitTimeoutText
	case errors.Is(err, errOperationTimeout):
		r.State, r.ErrorCode, r.Message = "failed", "OPERATION_TIMEOUT", operationTimeoutText
	case errors.Is(err, errCancelled) || op.CancelRequested() ||
		errors.Is(budget.Err(), context.Canceled) && errors.Is(err, context.Canceled):
		r.State = "cancelled"
	default:
		r.State = "failed"
		if r.Message == "" {
			r.Message = err.Error()
		}
		if r.ErrorCode == "" {
			r.ErrorCode = codeOf(err)
		}
	}
	r.FinishedAt, r.Stage = time.Now(), "finished"
	if r.WaitReason == "deadline_cleanup" {
		r.WaitReason = ""
	}
	for i, x := range c.live {
		if x == r {
			c.live = append(c.live[:i], c.live[i+1:]...)
			break
		}
	}
	if persistErr := c.addReceiptLocked(r); persistErr != nil {
		err = errors.Join(err, persistErr)
	}
	c.running = nil
	c.mu.Unlock()
	op.Finish(err)
	return err
}

// bindCooperativeCancel closes the window between accepting cancellation and
// installing the stage's cancel function. Either this check or cancelRunning
// observes the request, regardless of which wins the race.
func (c *Coordinator) bindCooperativeCancel(op *Operation, cancel context.CancelFunc) {
	c.mu.Lock()
	c.cancel = cancel
	c.mu.Unlock()
	if op.CancelRequested() {
		cancel()
	}
}

var (
	errCancelled        = errors.New("OPERATION_CANCELLED: Операция отменена.")
	errOperationTimeout = fmt.Errorf("OPERATION_TIMEOUT: %s: %w", operationTimeoutText, context.DeadlineExceeded)
	errQueueWaitTimeout = fmt.Errorf("QUEUE_WAIT_TIMEOUT: %s: %w", queueWaitTimeoutText, context.DeadlineExceeded)
)

const operationTimeoutText = "Истекло время выполнения операции."
const queueWaitTimeoutText = "Истекло время ожидания. Причину блокировки можно проверить в разделе BROray."

func safeRun(fn func(*Task) error, t *Task) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = errors.New("INTERNAL_ERROR: stage panic")
		}
	}()
	return fn(t)
}

func codeOf(err error) string {
	m := err.Error()
	if i := strings.Index(m, ":"); i > 0 && strings.ToUpper(m[:i]) == m[:i] && !strings.Contains(m[:i], " ") {
		return m[:i]
	}
	return "OPERATION_FAILED"
}

// CancelRunning requests cancellation of the running queued request if its
// current stage is cooperative. Returns false if protected or none.
func (c *Coordinator) cancelRunning(opID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running == nil || c.running.OperationID != opID || c.cancel == nil {
		return false
	}
	c.cancel()
	return true
}
