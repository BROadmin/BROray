package geodata

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/BROadmin/broray/internal/platform"
	"golang.org/x/sys/unix"
)

// Keep the immutable manifests and their revision chain. Only verified payloads
// are retired. A durable marker precedes the first unlink in each generation.
const retiredFile = "retired.v1"

func retiredAt(dir *os.File, revision string) (bool, error) {
	b, err := readBounded(dir, retiredFile, 128)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || string(b) != revision {
		return false, ErrStale
	}
	return true, nil
}

type HistoryPlan struct {
	Identity string
	Bytes    int64
}
type retireGroup struct {
	snap    Snapshot
	retired bool
	assets  []storedAsset
}

func (s *Store) retirement(ctx context.Context) (HistoryPlan, []retireGroup, error) {
	var plan HistoryPlan
	current, err := s.loadMetadata(ctx)
	if err != nil || current.Revision == "" {
		return plan, nil, err
	}
	history, err := s.walkHistory(ctx, current, true)
	if err != nil || len(history) < 3 {
		return plan, nil, err
	}
	p, err := s.readPending()
	if err != nil {
		return plan, nil, err
	}
	var proof strings.Builder
	fmt.Fprintln(&proof, current.Revision)
	if p != nil {
		fmt.Fprintln(&proof, *p)
		// Even an outdated receipt must never authorize removal of its target.
		for _, snap := range history[2:] {
			if snap.Generation == p.Generation || snap.Revision == p.BaseRevision || snap.Revision == p.Revision {
				return plan, nil, ErrPendingChanged
			}
		}
	}
	type inode struct{ dev, ino uint64 }
	links := map[inode]uint64{}
	var groups []retireGroup
	for i, snap := range history {
		if err := ctx.Err(); err != nil {
			return plan, nil, err
		}
		dir, e := platform.OpenDirAtNoFollow(s.dir, snap.Generation)
		if e != nil {
			return plan, nil, e
		}
		retired, e := retiredAt(dir, snap.Revision)
		if e != nil || retired && i == 0 {
			dir.Close()
			return plan, nil, ErrStale
		}
		if i < 2 {
			dir.Close()
			if !retired {
				if e = s.verify(ctx, snap); e != nil {
					return plan, nil, e
				}
			}
			continue
		}
		g := retireGroup{snap: snap, retired: retired}
		fmt.Fprintln(&proof, snap.Revision, retired)
		for _, asset := range snap.Assets {
			st, e := checkedAsset(dir, asset)
			if retired && errors.Is(e, os.ErrNotExist) {
				continue
			}
			if e != nil {
				dir.Close()
				return plan, nil, e
			}
			g.assets = append(g.assets, storedAsset{asset, st})
			fmt.Fprintln(&proof, asset.Path, assetIdentity(st))
			k := inode{uint64(st.Dev), uint64(st.Ino)}
			links[k]++
			if links[k] == uint64(st.Nlink) {
				plan.Bytes += asset.Bytes
			}
		}
		dir.Close()
		if len(g.assets) > 0 || !retired {
			groups = append(groups, g)
		}
	}
	if len(groups) > 0 {
		plan.Identity = digest([]byte(proof.String()))
	}
	return plan, groups, s.checkRoot()
}

// PlanHistory binds the preview to the head, pending update and file identities.
func (s *Store) PlanHistory(ctx context.Context) (HistoryPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.lock(ctx); err != nil {
		return HistoryPlan{}, err
	}
	defer s.unlock()
	p, _, err := s.retirement(ctx)
	return p, err
}

// HistoryAssets enumerates the exact links a verified retirement will remove.
// Keep allocation accounting outside the deletion authorization record.
func (s *Store) HistoryAssets(ctx context.Context, expected HistoryPlan) ([]unix.Stat_t, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.lock(ctx); err != nil {
		return nil, err
	}
	defer s.unlock()
	plan, groups, err := s.retirement(ctx)
	if err != nil {
		return nil, err
	}
	if plan != expected || plan.Identity == "" {
		return nil, ErrStale
	}
	var out []unix.Stat_t
	for _, g := range groups {
		for _, asset := range g.assets {
			out = append(out, asset.stat)
		}
	}
	return out, nil
}

// TrimHistory requires the application's mutation fence. The caller either
// supplies a confirmed preview or plans immediately after policy confirmation.
func (s *Store) TrimHistory(ctx context.Context, expected HistoryPlan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	plan, groups, err := s.retirement(ctx)
	if err != nil {
		return err
	}
	if plan != expected || plan.Identity == "" {
		return ErrStale
	}
	for i := len(groups) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.retire(ctx, groups[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) retire(ctx context.Context, g retireGroup) error {
	dir, err := platform.OpenDirAtNoFollow(s.dir, g.snap.Generation)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err = s.checkRoot(); err != nil {
		return err
	}
	fd := int(dir.Fd())
	if !g.retired {
		var nonce [16]byte
		if _, err = rand.Read(nonce[:]); err != nil {
			return err
		}
		temp := fmt.Sprintf(".retire-%x", nonce)
		if err = platform.WriteNewRegularAtNoFollow(dir, temp, []byte(g.snap.Revision), 0600); err != nil {
			return err
		}
		defer unix.Unlinkat(fd, temp, 0)
		if err = unix.Renameat(fd, temp, fd, retiredFile); err != nil {
			return err
		}
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	if ok, e := retiredAt(dir, g.snap.Revision); e != nil || !ok {
		return ErrStale
	}
	for _, item := range g.assets {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, e := checkedAsset(dir, item.asset)
		if e != nil || !unchangedAsset(item.stat, st) || !s.assetParentMatches(item.asset, dir) {
			return ErrStale
		}
		if err = unix.Unlinkat(fd, item.asset.Name, 0); err != nil {
			return err
		}
	}
	return dir.Sync()
}

// History is trimmed only once the route policy journal has confirmed the new
// state. An interrupted or busy cleanup can be retried from the cleanup page.
func (s *Store) LimitHistory(ctx context.Context) error {
	p, e := s.PlanHistory(ctx)
	if e != nil || p.Identity == "" {
		return e
	}
	return s.TrimHistory(ctx, p)
}
