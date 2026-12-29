package keenetic

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/BROadmin/broray/internal/compat"
)

var errReserveInterface = errors.New("RESERVE_INTERFACE_UNCONFIRMED")

func (s *service) VerifyOwnedInterfaceConfiguration(ctx context.Context, description string) (compat.OwnedInterfaceTarget, error) {
	return s.verifyOwnedInterfaceTarget(ctx, description, false, nil)
}

func (s *service) VerifyOwnedInterfaceTarget(ctx context.Context, description string) (compat.OwnedInterfaceTarget, error) {
	return s.verifyOwnedInterfaceTarget(ctx, description, true, nil)
}

// Configuration ownership survives a disconnected core. Commit verification
// additionally requires the existing live SOCKS/interface readiness checks.
func (s *service) verifyOwnedInterfaceTarget(ctx context.Context, description string, live bool, witness func(compat.OwnedInterfaceTarget) error) (verified compat.OwnedInterfaceTarget, retErr error) {
	if ctx.Err() != nil || !compat.FenceHeld(ctx) || !validDescription(description) {
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	timing := interfaceTiming{start: time.Now(), stage: "lock"}
	defer func() { timing.report(s, ctx, live, retErr) }()
	if err := timing.enter(ctx, s); err != nil {
		return compat.OwnedInterfaceTarget{}, err
	}
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return compat.OwnedInterfaceTarget{}, err
	}
	timing.stage = "description"
	expected, ok := s.expectedDescription()
	if !ok || expected != description {
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	sn := timing.snapshot(ctx, s, "before", &timing.before)
	if sn.err != nil {
		if !live && witness == nil {
			return compat.OwnedInterfaceTarget{}, compat.ErrOwnedInterfaceConfigRead
		}
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	timing.stage = "before-ownership"
	name := s.ownerName(sn)
	if name == "" {
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	r, ok := s.ownerValid(sn, name)
	e := s.readExpected(ctx, name)
	if !ok || r.SchemaVersion != 2 || (live && !e.Active) || e.Listen == "" || !validPort(e.Port) ||
		r.Description != description || r.Upstream.Host != e.Listen || r.Upstream.Port != e.Port || (live && !timing.ready(ctx, s, "before", &timing.before, name, description)) {
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	timing.stage = "before-target"
	addr, err := netip.ParseAddr(e.Listen)
	if err != nil || !addr.Is4() || addr.IsUnspecified() {
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	block, result := extractBlock(sn.running, name)
	if result != blockOK || len(block) < 2 {
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	target := compat.OwnedInterfaceTarget{Name: name, Upstream: netip.AddrPortFrom(addr, uint16(e.Port)), DescriptionLine: block[1]}
	if witness != nil {
		timing.stage = "witness"
		if err := ctx.Err(); err != nil {
			return compat.OwnedInterfaceTarget{}, err
		}
		start := time.Now()
		err := witness(target)
		timing.witness = time.Since(start)
		if err != nil {
			return compat.OwnedInterfaceTarget{}, err
		}
	}
	// Re-read native ownership and runtime after the caller's local witness.
	// A management status cache cannot take the place of either observation.
	snAfter := timing.snapshot(ctx, s, "after", &timing.after)
	if snAfter.err != nil {
		if !live && witness == nil {
			return compat.OwnedInterfaceTarget{}, compat.ErrOwnedInterfaceConfigRead
		}
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	timing.stage = "after-ownership"
	after, ok := s.ownerValid(snAfter, name)
	finalDescription, descriptionOK := s.expectedDescription()
	afterBlock, result := extractBlock(snAfter.running, name)
	if !ok || after != r || !descriptionOK || finalDescription != description ||
		result != blockOK || len(afterBlock) < 2 || afterBlock[1] != target.DescriptionLine ||
		s.readExpected(ctx, name) != e || (live && !timing.ready(ctx, s, "after", &timing.after, name, description)) || ctx.Err() != nil {
		return compat.OwnedInterfaceTarget{}, errReserveInterface
	}
	timing.stage = "complete"
	return target, nil
}

func (s *service) VerifyOwnedInterface(ctx context.Context, description string) (string, error) {
	target, err := s.VerifyOwnedInterfaceTarget(ctx, description)
	return target.Name, err
}
