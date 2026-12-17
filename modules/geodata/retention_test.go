package geodata

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestR10Retention(t *testing.T) {
	for _, mode := range []string{"auto", "pending", "interrupted", "tamper", "symlink", "extra-link", "new-pending"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			ctx := context.Background()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			s, e := Open(dir)
			must(e)
			defer s.Close()
			makeNext := func(i byte) *Candidate {
				b := []byte{10, 14, 10, 2, 'F', 'I', 18, 8, 10, 4, i, 2, 3, 0, 16, 24}
				c, e := s.Prepare(ctx, Selection{CountryCodes: []string{"fi"}}, Revisions{GeoIP: strings.Repeat("a", 40)}, func(context.Context, Source) ([]byte, error) { return b, nil }, func(context.Context, Snapshot) error { return nil })
				must(e)
				return c
			}
			var history []Snapshot
			rev := ""
			for i := byte(1); i <= 4; i++ {
				snap, e := s.Commit(ctx, makeNext(i), rev)
				must(e)
				history = append(history, snap)
				rev = snap.Revision
				if mode == "auto" {
					must(s.LimitHistory(ctx))
				}
			}
			old := filepath.Join(dir, history[0].Assets[0].Path)
			first := filepath.Join(dir, history[1].Assets[0].Path)
			active := filepath.Join(dir, history[3].Assets[0].Path)
			rollback := filepath.Join(dir, history[2].Assets[0].Path)
			policy := strings.Repeat("a", 64)
			pending := func() *PendingUpdate { p, e := s.StagePending(ctx, makeNext(8), policy, time.Now()); must(e); return p }
			var p *PendingUpdate
			switch mode {
			case "pending":
				p = pending()
			case "interrupted":
				must(os.WriteFile(filepath.Join(filepath.Dir(old), retiredFile), []byte(history[0].Revision), 0600))
			case "extra-link":
				must(os.Link(old, filepath.Join(dir, "external.dat")))
			case "tamper", "symlink", "new-pending":
				plan, e := s.PlanHistory(ctx)
				must(e)
				if mode == "symlink" {
					must(os.Remove(first))
					must(os.Symlink(active, first))
				} else if mode == "tamper" {
					must(os.WriteFile(rollback, []byte("bad"), 0600))
				} else {
					pending()
				}
				if s.TrimHistory(ctx, plan) == nil {
					t.Fatal("unsafe trim")
				}
				if _, e = os.Stat(old); e != nil {
					t.Fatal("partial deletion")
				}
				return
			}
			if mode != "auto" {
				plan, e := s.PlanHistory(ctx)
				must(e)
				if mode == "extra-link" && plan.Bytes != 16 {
					t.Fatal("overstated hardlink savings")
				}
				must(s.TrimHistory(ctx, plan))
			}
			for _, path := range []string{first, old} {
				if _, e := os.Lstat(path); !os.IsNotExist(e) {
					t.Fatal("old data remains")
				}
			}
			must(s.LimitHistory(ctx))
			if p != nil {
				c, _, e := s.ReopenPending(ctx, policy, p.Revision)
				must(e)
				if c.Snapshot().Revision != p.Revision {
					t.Fatal("pending changed")
				}
			}
			cur, e := s.Load(ctx)
			must(e)
			if cur.Revision != rev {
				t.Fatal("current changed")
			}
			back, e := s.Rollback(ctx, rev)
			must(e)
			if back.Revision != history[2].Revision {
				t.Fatal("rollback lost")
			}
			if _, e = s.Rollback(ctx, back.Revision); e == nil {
				t.Fatal("retired generation activated")
			}
			_, e = s.Load(ctx)
			must(e)
		})
	}
}
