package routes

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/modules/routepolicy"
)

type premiumRouting struct {
	Partial bool                `json:"partial"`
	Lists   []premiumRouteMatch `json:"lists"`
}

type premiumRouteMatch struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Keenetic string `json:"keenetic"`
}

// A check can reuse the same router observation for IP conflict detection
// and the explanation, including a failed observation.
type premiumRouteRead struct {
	snapshot keenetic.DomainRouteSnapshot
	tried    bool
	ok       bool
}

func (read *premiumRouteRead) observe(ctx context.Context, e *engine) bool {
	if !read.tried {
		read.tried = true
		if rc := e.nativeDomainRCI(); rc != nil {
			snapshot, err := rc.ReadDomainRoutes(ctx)
			if err == nil {
				read.snapshot, read.ok = snapshot, true
			}
		}
	}
	return read.ok
}

func matchesPremiumTarget(target, entry string, exact bool) bool {
	entry, ok := keenetic.DNSRouteTarget(entry)
	if !ok {
		return false
	}
	if target == entry {
		return true
	}
	if _, err := netip.ParseAddr(target); err == nil {
		return false
	}
	if _, err := netip.ParseAddr(entry); err == nil {
		return false
	}
	return !exact && strings.HasSuffix(target, "."+entry)
}

func premiumTargetsContain(entries []string, target string) bool {
	for _, entry := range entries {
		if matchesPremiumTarget(target, entry, false) {
			return true
		}
	}
	return false
}

// inspectPremiumRouting reports stored matches and separately confirms the
// exact managed DNS rule that Keenetic returned at the time of this check.
func (e *engine) inspectPremiumRouting(parent context.Context, target string, read *premiumRouteRead) *premiumRouting {
	ctx, cancel := context.WithTimeout(compat.WithFence(parent), 2*time.Second)
	defer cancel()
	result := &premiumRouting{Lists: []premiumRouteMatch{}}
	add := func(id, name, state, router string) {
		if name == "" {
			name = id
		}
		result.Lists = append(result.Lists, premiumRouteMatch{ID: id, Name: name, State: state, Keenetic: router})
		if router == "unconfirmed" {
			result.Partial = true
		}
	}
	ids, err := nativeDomainRecordIDs(e.root)
	result.Partial = err != nil
	records := make(map[string]*nativeDomainRecord, len(ids))
	for _, id := range ids {
		records[id] = nil
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			result.Partial = true
			break
		}
		record, err := readNativeDomainRecord(nativeDomainRecordPath(e.root, id), id)
		if err != nil {
			result.Partial = true
			continue
		}
		if record == nil {
			result.Partial = true
			continue
		}
		records[id] = record
		if !premiumTargetsContain(record.Preview.Domains, target) {
			continue
		}
		name := record.Preview.Name
		if preset, ok := nativeDomainPresetByID(id); ok {
			name = preset.Name
		}
		state, router := "pending", "unconfirmed"
		if record.Phase == "enabled" {
			state = "enabled"
			if record.Binding != nil && record.Binding.Group == record.Group && record.Binding.Interface == record.Interface &&
				record.Interface == e.managedInterface() && read.observe(ctx, e) &&
				read.snapshot.ConfirmsDomainRoute(record.Description, record.Preview.Domains, *record.Binding) {
				router = "confirmed"
			}
		}
		add(id, name, state, router)
	}
	for _, list := range premiumLists {
		if _, tracked := records[list.id]; tracked {
			continue
		}
		saved, err := e.readSavedPremium(list)
		if err != nil {
			result.Partial = true
		} else if saved != nil && premiumTargetsContain(saved.Domains, target) {
			add(list.id, list.name, "disabled", "not-applicable")
		}
	}
	drafts, err := e.dnsDrafts(ctx)
	result.Partial = result.Partial || err != nil
	state, err := routepolicy.ReadState(ctx, e.root)
	result.Partial = result.Partial || err != nil || ctx.Err() != nil
	legacy := make(map[string]bool)
	if err == nil {
		for _, rule := range state.Rules {
			legacy[rule.ID] = rule.Enabled
		}
	}
	for id, draft := range drafts {
		if !premiumTargetsContain(draft.Domains, target) {
			continue
		}
		if record, tracked := records[id]; tracked {
			if record == nil || !premiumTargetsContain(record.Preview.Domains, target) {
				add(id, draft.Name, "pending", "unconfirmed")
			}
			continue
		}
		if err != nil {
			add(id, draft.Name, "pending", "unconfirmed")
		} else if legacy[id] {
			add(id, draft.Name, "enabled", "unconfirmed")
		} else {
			add(id, draft.Name, "disabled", "not-applicable")
		}
	}
	// Legacy domain lists can still be saved in the policy store. Their
	// enabled state cannot attest a native DNS rule.
	if err == nil {
		for _, rule := range state.Rules {
			if _, tracked := records[rule.ID]; tracked || drafts[rule.ID] != nil || len(rule.CountryCodes) != 0 || len(rule.GeoSiteTags) != 0 {
				continue
			}
			for _, entry := range rule.Domains {
				kind, name, _ := strings.Cut(entry, ":")
				if (kind == "full" || kind == "domain") && matchesPremiumTarget(target, name, kind == "full") {
					if rule.Enabled {
						add(rule.ID, rule.Name, "enabled", "unconfirmed")
					} else {
						add(rule.ID, rule.Name, "disabled", "not-applicable")
					}
					break
				}
			}
		}
	}
	sort.Slice(result.Lists, func(i, j int) bool { return result.Lists[i].ID < result.Lists[j].ID })
	return result
}
