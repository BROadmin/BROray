package routes

import (
	"encoding/json"
	"errors"
	"os"
	"slices"

	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/internal/platform"
)

var premiumLists = [...]premiumListSpec{premiumDomainList, premiumIPList}

func premiumListByID(id string) (premiumListSpec, bool) {
	for _, list := range premiumLists {
		if list.id == id {
			return list, true
		}
	}
	return premiumListSpec{}, false
}

func (e *engine) savedPremiumPath(list premiumListSpec) string {
	// A saved composition carries no router ownership. It is also outside
	// the active journal namespace read by older versions of BROray.
	return e.p("premium-saved-" + list.id + ".json")
}

func (e *engine) readSavedPremium(list premiumListSpec) (*nativeDomainPreview, error) {
	data, err := platform.ReadRegularNoFollow(e.savedPremiumPath(list))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var preview nativeDomainPreview
	if len(data) > 1<<20 || json.Unmarshal(data, &preview) != nil || !validSavedPremium(preview, list) {
		return nil, errors.New("invalid saved Premium list")
	}
	return &preview, nil
}

func (e *engine) savePremium(preview nativeDomainPreview, list premiumListSpec) error {
	if !validSavedPremium(preview, list) {
		return errors.New("invalid Premium list composition")
	}
	data, err := json.Marshal(preview)
	if err != nil {
		return err
	}
	return platform.WriteFileAtomicNoFollow(e.savedPremiumPath(list), data, 0600)
}

func validSavedPremium(preview nativeDomainPreview, list premiumListSpec) bool {
	if !premiumPreviewMatches(preview, list) || len(preview.Skipped) != 0 {
		return false
	}
	for i, value := range preview.Domains {
		if i > 0 && value <= preview.Domains[i-1] {
			return false
		}
		if list.isIP {
			addr, ok := premiumIP(value)
			if !ok || addr.String() != value {
				return false
			}
		} else if target, ok := keenetic.DNSRouteTarget(value); !ok || target != value || !keenetic.ValidNativeDomainName(target) {
			return false
		}
	}
	return true
}

func (e *engine) appendSavedPremium(saved *nativeDomainPreview, target string, list premiumListSpec) (nativeDomainRecord, bool, error) {
	if slices.Contains(saved.Domains, target) {
		return nativeDomainRecord{Phase: "disabled", Preview: *saved}, true, nil
	}
	if len(saved.Domains) >= 256 {
		return nativeDomainRecord{}, false, errors.New("premium list too large")
	}
	saved.Domains = append(saved.Domains, target)
	slices.Sort(saved.Domains)
	saved.Hash = premiumListHash(saved.Domains)
	if err := e.savePremium(*saved, list); err != nil {
		return nativeDomainRecord{}, false, err
	}
	return nativeDomainRecord{Phase: "disabled", Preview: *saved}, false, nil
}
