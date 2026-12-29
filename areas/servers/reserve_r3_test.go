package servers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

// Six sequential KN-1811 observations, in the order seen by the local witness.
func TestR3MeasuredSwitch(t *testing.T) {
	f, m, result := reserveSwitchFixture(t)
	d := f.e.d
	verify := d.Svc.KeeneticVerifyInterfaceTarget
	times := []time.Duration{14170 * time.Millisecond, 6890 * time.Millisecond}
	calls := 0
	d.Svc.KeeneticVerifyInterfaceTarget = func(ctx context.Context, desc string) (compat.OwnedInterfaceTarget, error) {
		if ActiveID(d) == f.backup {
			calls++
			if calls > len(times) {
				t.Fatal("retried a valid slow proof")
			}
			select {
			case <-ctx.Done():
				return compat.OwnedInterfaceTarget{}, ctx.Err()
			case <-time.After(times[calls-1]):
			}
		}
		return verify(ctx, desc)
	}
	err := f.e.s.switchReserve(f.ctx, m, result)
	if err != nil || calls != 2 || m.binding == nil || m.binding.snapshot.Generation != result.Guard.snapshot.Generation+1 || ActiveID(d) != f.backup || m.recovery != nil {
		t.Fatalf("valid 21060ms confirmation failed calls=%d err=%v", calls, err)
	}
	if pending, e := reserve.TransactionPending(f.ctx, d.Root); e != nil || pending {
		t.Fatal("uncommitted slow switch", e)
	}
}

// Expire the original selection, then exercise the independent rollback
// through the two configuration reads and the two live reads. The other
// branch leaves the forward runtime in place and requires traffic evidence.
func TestR3SwitchRepair(t *testing.T) {
	for _, recoverForward := range []bool{false, true} {
		name := "rollback"
		if recoverForward {
			name = "recovery"
		}
		t.Run(name, func(t *testing.T) {
			f, m, result := reserveSwitchFixture(t)
			s := f.e.s
			d := f.e.d
			s.reserveMon = m
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			init := f.process.RuntimeSnapshot()
			cfg := d.Svc.KeeneticVerifyInterfaceConfiguration
			verify := d.Svc.KeeneticVerifyInterfaceTarget
			interrupted := false
			configCalls, liveCalls := 0, 0
			delay := func(c context.Context, call int, live bool) error {
				deadline, ok := c.Deadline()
				if !ok || time.Until(deadline) <= 0 {
					t.Fatal("missing or expired deadline")
				}
				if call == 1 {
					min, max := 35*time.Second, 40*time.Second
					if recoverForward && live {
						min, max = 43*time.Second, 50*time.Second
					}
					if left := time.Until(deadline); left < min || left > max {
						t.Fatalf("invalid remaining budget %s", left)
					}
				}
				// The configuration callback contains both snapshots. The live
				// fallback instead calls the target once on each side of the witness.
				durations := []time.Duration{(14160 + 6870) * time.Millisecond}
				if live {
					durations = []time.Duration{14170 * time.Millisecond, 6890 * time.Millisecond}
				}
				if call > len(durations) {
					t.Fatal("unexpected repeat")
				}
				select {
				case <-time.After(durations[call-1]):
					return nil
				case <-c.Done():
					return c.Err()
				}
			}
			d.Svc.KeeneticVerifyInterfaceConfiguration = func(c context.Context, desc string) (compat.OwnedInterfaceTarget, error) {
				if interrupted {
					if recoverForward {
						return compat.OwnedInterfaceTarget{}, context.DeadlineExceeded
					}
					configCalls++
					if err := delay(c, configCalls, false); err != nil {
						return compat.OwnedInterfaceTarget{}, err
					}
				}
				return cfg(c, desc)
			}
			d.Svc.KeeneticVerifyInterfaceTarget = func(c context.Context, desc string) (compat.OwnedInterfaceTarget, error) {
				if !interrupted && ActiveID(d) == f.backup {
					interrupted = true
					cancel()
					return compat.OwnedInterfaceTarget{}, context.Canceled
				}
				if interrupted {
					liveCalls++
					if err := delay(c, liveCalls, true); err != nil {
						return compat.OwnedInterfaceTarget{}, err
					}
				}
				return verify(c, desc)
			}
			err := s.switchReserve(ctx, m, result)
			if !interrupted {
				t.Fatal("switch never reached native verification", err)
			}
			if recoverForward {
				if !errors.Is(err, errReserveTransactionPending) || m.recovery == nil {
					t.Fatal("missing recovery", err)
				}
				if err = d.Lock.MarkPending(false); err != nil {
					t.Fatal(err)
				}
				child := f.process.RuntimeSnapshot()
				called := false
				s.reserveRecoveryProbe = func(c context.Context, b reserveActiveBinding) bool {
					called = true
					return c.Err() == nil && child == b.snapshot && b.plan.node.ID == f.backup
				}
				if err = s.recoverReserveSwitch(f.ctx, true, ""); err != nil || !called || d.Lock.Busy() || ActiveID(d) != f.backup || f.process.RuntimeSnapshot() != child {
					t.Fatal("slow forward proof failed", err)
				}
			} else if !errors.Is(err, errReserveSwitchRolledBack) || configCalls != 1 || ActiveID(d) != f.plan.node.ID || f.process.RuntimeSnapshot().Generation != init.Generation+2 {
				t.Fatal("independent rollback failed", err, configCalls)
			}
			if pending, e := reserve.TransactionPending(f.ctx, d.Root); e != nil || pending || liveCalls != 2 {
				t.Fatal("incomplete repair", pending, e, liveCalls)
			}
		})
	}
}
