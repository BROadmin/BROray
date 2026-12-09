package servers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

func (s *svc) reserveInterfaceDescription() (string, error) {
	prefs, err := readReservePreferences(s.d)
	if err != nil {
		return "", err
	}
	return s.modeInterfaceDescription(prefs.Enabled)
}

func automaticSelectionEnabled(settings map[string]any) bool {
	return settings["enabled"] == true || settings["enabled"] == "true"
}

func (s *svc) modeInterfaceDescription(reserveEnabled bool) (string, error) {
	path := autoSwitchFile(s.d)
	settings, ok := readObjectFile(path)
	if !ok {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("invalid automatic server selection settings")
		}
	}
	switch settings["enabled"] {
	case nil, true, false, "true", "false":
	default:
		return "", errors.New("invalid automatic server selection flag")
	}
	auto := automaticSelectionEnabled(settings)
	if reserveEnabled {
		return reserve.InterfaceDescription(auto), nil
	}
	if auto {
		return "BROray - auto", nil
	}
	return "", nil
}

func (s *svc) ordinaryInterfaceDescription() (string, error) {
	if description, err := s.modeInterfaceDescription(false); description != "" || err != nil {
		return description, err
	}
	return s.d.Svc.OrdinaryInterfaceDescription()
}

func (s *svc) previewOrdinaryInterfaceDescription(name string) (string, error) {
	if description, err := s.modeInterfaceDescription(false); description != "" || err != nil {
		return description, err
	}
	return s.d.Svc.PreviewOrdinaryDescription(name)
}

// The receipt supplies an expected label, including a label written by an
// older version. Callers still prove owned running and saved configuration.
func (s *svc) recordedReserveInterfaceDescription() (string, error) {
	receipt, err := reserveRuntimeFile(s.d.Path("config", "interface.json"), 64<<10)
	var saved struct {
		Description string `json:"description"`
	}
	if err == nil && json.Unmarshal(receipt, &saved) == nil && reserve.IsInterfaceDescription(saved.Description) {
		return saved.Description, nil
	}
	return s.modeInterfaceDescription(true)
}

// Call after saving the mode while the settings operation holds the fence.
func (s *svc) syncAutoSelectionDescription(ctx context.Context) {
	if !compat.FenceHeld(ctx) || ActiveID(s.d) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(compat.WithFence(s.d.Ctx), 60*time.Second)
	defer cancel()
	if err := s.d.Svc.SyncOwnedInterfaceDescription(ctx); err != nil {
		s.logf("ПРЕДУПРЕЖДЕНИЕ: описание интерфейса не обновлено: %v", err)
	}
}
