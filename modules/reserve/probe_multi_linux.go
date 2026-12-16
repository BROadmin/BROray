package reserve

import (
	"context"
	"strings"
	"sync"

	"github.com/BROadmin/broray/modules/health"
)

type probeAccount struct{ user, password string }

type controlRun struct {
	controls []health.ControlObservation
	healthy  bool
}

func healthProbeAccounts(cfg map[string]any) []probeAccount {
	inbounds, _ := cfg["inbounds"].([]any)
	if len(inbounds) == 0 {
		return nil
	}
	inbound, _ := inbounds[len(inbounds)-1].(map[string]any)
	settings, _ := inbound["settings"].(map[string]any)
	list, _ := settings["accounts"].([]any)
	if inbound["tag"] != HealthInboundTag || settings["auth"] != "password" || len(list) == 0 || len(list) > 48 {
		return nil
	}
	result := make([]probeAccount, 0, len(list))
	for _, value := range list {
		account, _ := value.(map[string]any)
		user, _ := account["user"].(string)
		password, _ := account["pass"].(string)
		if user == "" || len(password) != 64 {
			return nil
		}
		result = append(result, probeAccount{user: user, password: password})
	}
	return result
}

func runProfileControls(ctx context.Context, accounts []probeAccount, probe func(probeAccount) controlRun) (string, []health.ControlObservation) {
	var required, witnesses []probeAccount
	for _, account := range accounts {
		if strings.HasPrefix(account.user, healthWitnessPrefix) {
			witnesses = append(witnesses, account)
		} else {
			required = append(required, account)
		}
	}
	if len(required) == 0 {
		return "unknown", nil
	}
	checks := runControlBatch(ctx, required, probe)
	if ctx.Err() != nil {
		return "unknown", nil
	}
	passed := 0
	var failure []health.ControlObservation
	for _, check := range checks {
		if check.healthy {
			passed++
		} else if failure == nil {
			failure = check.controls
		}
	}
	if passed == len(required) {
		return "healthy", checks[0].controls
	}
	if passed != 0 || !completeControlFailures(checks) {
		return "unknown", failure
	}
	// Round robin and random can select a failed member of a healthy group.
	// Confirm the rest of the possible exits before reporting a profile outage.
	if results := runControlBatch(ctx, witnesses, probe); ctx.Err() != nil || !completeControlFailures(results) {
		return "unknown", failure
	}
	return "unhealthy", failure
}

func completeControlFailures(checks []controlRun) bool {
	for _, check := range checks {
		if check.healthy || len(check.controls) != len(health.ActiveControls()) {
			return false
		}
	}
	return true
}

func runControlBatch(ctx context.Context, accounts []probeAccount, probe func(probeAccount) controlRun) []controlRun {
	const parallel = 4
	results := make([]controlRun, len(accounts))
	for offset := 0; offset < len(accounts) && ctx.Err() == nil; offset += parallel {
		var group sync.WaitGroup
		for i := offset; i < min(offset+parallel, len(accounts)); i++ {
			group.Add(1)
			go func(i int) {
				defer group.Done()
				results[i] = probe(accounts[i])
			}(i)
		}
		group.Wait()
	}
	return results
}
