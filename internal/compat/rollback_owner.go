package compat

import (
	"context"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
	"path/filepath"
)

// RunWithOwner never releases or adopts the fence. Its callback may not call
// GlobalLock methods. The supplied check is safe inside journal callbacks.
func (g *GlobalLock) RunWithOwner(owner Holder, run func(func() error) error) error {
	return g.runWithOwner(owner, nil, run)
}

// Reuse only the concrete cold lease which already retains this root's
// exclusions. A busy lock never authorizes a generic skip or PID-based adoption.
func (g *GlobalLock) RunWithStoppedProfile(root platform.Root, owner Holder, lease *reserve.StoppedProfileLease, run func(func() error) error) error {
	if lease == nil || g.file != filepath.Join(root.Run(), "global-operation.json") {
		return ErrReserveTransactionPending
	}
	return g.runWithOwner(owner, func() error { return lease.Check(context.Background(), root) }, run)
}

func (g *GlobalLock) runWithOwner(owner Holder, existingExclusions func() error, run func(func() error) error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ambiguous || g.cur == nil || *g.cur != owner || run == nil {
		return ErrReserveTransactionPending
	}
	if g.ownerMatchesLocked() != nil {
		g.ambiguous = true
		return ErrReserveTransactionPending
	}
	guards := make(map[string]*platform.Lock)
	var external []string
	if existingExclusions == nil {
		external = g.external
	}
	for _, path := range external {
		guard, err := platform.TryLockNoFollow(path)
		if err != nil {
			return err
		}
		guards[path] = guard
		defer guard.Release()
	}
	check := func() error {
		if g.cur == nil || *g.cur != owner || g.ownerMatchesLocked() != nil {
			g.ambiguous = true
			return ErrReserveTransactionPending
		}
		for path, guard := range guards {
			if !guard.Owns(path) {
				return ErrReserveTransactionPending
			}
		}
		if existingExclusions != nil {
			return existingExclusions()
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if err := run(check); err != nil {
		return err
	}
	return check()
}
