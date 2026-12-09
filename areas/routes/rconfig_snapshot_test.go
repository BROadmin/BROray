package routes

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/keenetic"
)

type blockedSnapshotTransport struct {
	keenetic.Transport
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (t *blockedSnapshotTransport) RunningConfig(ctx context.Context) ([]string, error) {
	if t.calls.Add(1) == 1 {
		close(t.entered)
	}
	select {
	case <-t.release:
		return []string{"ip route 198.51.100.0 255.255.255.0 Proxy0 1200"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestConfigSnapshotCancelledWaiterReturnsWhileReadIsBlocked(t *testing.T) {
	transport := &blockedSnapshotTransport{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	e := &engine{T: transport}
	first := make(chan error, 1)
	go func() {
		_, err := e.configSnapshot(context.Background(), pageConfigTTL)
		first <- err
	}()
	defer close(transport.release)
	select {
	case <-transport.entered:
	case <-time.After(time.Second):
		t.Fatal("fixture did not reach underlying running-config read")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	second := make(chan error, 1)
	go func() {
		_, err := e.configSnapshot(ctx, pageConfigTTL)
		second <- err
	}()
	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller returned %v", err)
		}
	case <-time.After(300 * time.Millisecond):
		t.Error("cancelled summary request still blocked behind in-flight running-config")
	}
	if transport.calls.Load() != 1 {
		t.Errorf("cancelled waiter started another read, got %d calls", transport.calls.Load())
	}
}

type orderedSnapshotTransport struct {
	keenetic.Transport
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (t *orderedSnapshotTransport) RunningConfig(ctx context.Context) ([]string, error) {
	if t.calls.Add(1) == 1 {
		close(t.entered)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.release:
		}
		return []string{"ip route 192.0.2.0 255.255.255.0 Proxy0 1200"}, nil
	}
	return []string{"ip route 198.51.100.0 255.255.255.0 Proxy0 1200"}, nil
}

type snapshotResult struct {
	snapshot *rcSnapshot
	err      error
}

func awaitSnapshot(t *testing.T, ch <-chan snapshotResult) *rcSnapshot {
	t.Helper()
	select {
	case r := <-ch:
		if r.err != nil || r.snapshot == nil {
			t.Fatalf("snapshot: %v", r.err)
		}
		return r.snapshot
	case <-time.After(5 * time.Second):
		t.Fatal("snapshot did not resolve")
		return nil
	}
}

func TestConfigSnapshotCoalescesHealthyWaiters(t *testing.T) {
	transport := &orderedSnapshotTransport{entered: make(chan struct{}), release: make(chan struct{})}
	e := &engine{T: transport}
	results := make(chan snapshotResult, 12)
	for range 12 {
		go func() {
			s, err := e.configSnapshot(context.Background(), pageConfigTTL)
			results <- snapshotResult{s, err}
		}()
	}
	<-transport.entered
	close(transport.release)
	first := awaitSnapshot(t, results)
	for range 11 {
		if awaitSnapshot(t, results) != first {
			t.Fatal("waiter did not share the validated read")
		}
	}
	if transport.calls.Load() != 1 {
		t.Fatalf("running-config read %d times", transport.calls.Load())
	}
}

func TestConfigSnapshotDoesNotOverwriteNewerDirectRead(t *testing.T) {
	transport := &orderedSnapshotTransport{entered: make(chan struct{}), release: make(chan struct{})}
	e := &engine{T: transport}
	passive := make(chan snapshotResult, 1)
	go func() {
		s, err := e.configSnapshot(context.Background(), pageConfigTTL)
		passive <- snapshotResult{s, err}
	}()
	<-transport.entered
	direct := make(chan snapshotResult, 1)
	go func() {
		s, err := e.fetchConfig(context.Background())
		direct <- snapshotResult{s, err}
	}()
	select {
	case fresh := <-direct:
		close(transport.release)
		if fresh.err != nil || fresh.snapshot == nil {
			t.Fatalf("direct read: %v", fresh.err)
		}
		if got := awaitSnapshot(t, passive); got != fresh.snapshot {
			t.Fatalf("stale refresh was returned: %v", got)
		}
	case <-time.After(3 * time.Second):
		close(transport.release)
		t.Fatal("authoritative direct read blocked behind passive status refresh")
	}
	if transport.calls.Load() != 2 {
		t.Fatalf("want two distinct reads, got %d", transport.calls.Load())
	}
}

func TestConfigSnapshotDoesNotRepublishInvalidatedRead(t *testing.T) {
	transport := &orderedSnapshotTransport{entered: make(chan struct{}), release: make(chan struct{})}
	e := &engine{T: transport}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(transport.release) }) }
	defer release()
	old := make(chan snapshotResult, 1)
	go func() {
		snapshot, err := e.configSnapshot(context.Background(), pageConfigTTL)
		old <- snapshotResult{snapshot, err}
	}()
	select {
	case <-transport.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first reading did not start")
	}
	newer := make(chan snapshotResult, 1)
	go func() {
		e.invalidateCache()
		snapshot, err := e.configSnapshot(context.Background(), pageConfigTTL)
		newer <- snapshotResult{snapshot, err}
	}()
	fresh := awaitSnapshot(t, newer)
	release()
	if got := awaitSnapshot(t, old); got != fresh {
		t.Fatal("the invalidated read was returned")
	}
	if got, err := e.configSnapshot(context.Background(), pageConfigTTL); err != nil || got != fresh {
		t.Fatalf("new generation cache was lost: %v", err)
	}
	if total := transport.calls.Load(); total != 2 {
		t.Fatalf("expected one read per generation, got %d", total)
	}
}

type observableWaitContext struct {
	context.Context
	observed chan struct{}
	once     sync.Once
}

func (ctx *observableWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.observed) })
	return ctx.Context.Done()
}

func TestConfigSnapshotFollowerCanRetryAfterLeaderCancellation(t *testing.T) {
	transport := &orderedSnapshotTransport{entered: make(chan struct{}), release: make(chan struct{})}
	e := &engine{T: transport}
	leaderContext, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leader := make(chan error, 1)
	go func() {
		_, err := e.configSnapshot(leaderContext, pageConfigTTL)
		leader <- err
	}()
	select {
	case <-transport.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not start")
	}
	ctx, cancelFollower := context.WithCancel(context.Background())
	defer cancelFollower()
	waitContext := &observableWaitContext{Context: ctx, observed: make(chan struct{})}
	follower := make(chan snapshotResult, 1)
	go func() {
		snapshot, err := e.configSnapshot(waitContext, pageConfigTTL)
		follower <- snapshotResult{snapshot, err}
	}()
	select {
	case <-waitContext.observed:
	case <-time.After(5 * time.Second):
		t.Fatal("follower did not start waiting on the same read")
	}
	cancelLeader()
	select {
	case err := <-leader:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled leader got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not return after cancellation")
	}
	fresh := awaitSnapshot(t, follower)
	if got, err := e.configSnapshot(context.Background(), pageConfigTTL); err != nil || got != fresh {
		t.Fatalf("follower did not publish its retry result: %v", err)
	}
	if total := transport.calls.Load(); total != 2 {
		t.Fatalf("expected one retry after leader cancellation, got %d reads", total)
	}
}
