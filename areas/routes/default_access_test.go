package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/BROadmin/broray/internal/keenetic"
)

func TestUninstallRemovesOnlyRecordedDefaultAccess(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	record := legacyDefaultAccessFixture(env.e.managedInterface())
	if err := saveNativeDomainRecord(env.e.defaultAccessPath(), record); err != nil {
		t.Fatal(err)
	}
	group := record.Group
	foreign := map[string]any{"description": "Foreign"}
	var include []map[string]string
	for _, host := range record.Preview.Domains {
		include = append(include, map[string]string{"address": host})
	}
	owned := map[string]any{"description": record.Description, "include": include}
	lists := map[string]any{"foreign": foreign, group: foreign}
	bindings := []keenetic.DomainRouteBinding{*record.Binding}
	mutations := 0
	rci := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var commands []map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&commands) != nil || len(commands) == 0 {
			http.Error(w, "invalid RCI request", http.StatusBadRequest)
			return
		}
		if commands[0]["show"] != nil {
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"show": map[string]any{"sc": map[string]any{"object-group": map[string]any{"fqdn": lists}}}},
				map[string]any{"show": map[string]any{"sc": map[string]any{"dns-proxy": map[string]any{"route": bindings}}}},
			})
			return
		}
		mutations++
		if raw := commands[0]["parse"]; raw != nil {
			var command string
			_ = json.Unmarshal(raw, &command)
			switch command {
			case "system configuration save":
			case "no dns-proxy route object-group " + group + " " + record.Interface:
				bindings = bindings[:0]
			default:
				t.Error("unexpected native command", command)
			}
			_, _ = w.Write([]byte(`[{"parse":{"status":[{"status":"message"}]}}]`))
			return
		}
		var command struct {
			FQDN []struct {
				Name string `json:"name"`
				No   bool   `json:"no"`
			} `json:"fqdn"`
		}
		if json.Unmarshal(commands[0]["object-group"], &command) != nil || len(command.FQDN) != 1 || command.FQDN[0].Name != group || !command.FQDN[0].No {
			t.Error("unexpected native object mutation")
			http.Error(w, "invalid route removal", http.StatusBadRequest)
			return
		}
		delete(lists, group)
		_, _ = w.Write([]byte(`[{}]`))
	}))
	defer rci.Close()
	env.e.T = keenetic.NewRCI(rci.URL)

	if err := env.e.uninstallRoutes(ctx); err == nil || mutations != 0 {
		t.Fatal("uninstall modified an unconfirmed group", err)
	}
	if receipt, err := env.e.readDefaultAccess(); err != nil || receipt == nil {
		t.Fatal("uninstall discarded the receipt after a protected removal", err)
	}
	lists[group] = owned
	if err := env.e.uninstallRoutes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, exists := lists[group]; exists || len(bindings) != 0 || !reflect.DeepEqual(lists["foreign"], foreign) || mutations != 4 {
		t.Fatal("uninstall failed to remove exactly the owned objects and save the result")
	}
	if receipt, err := env.e.readDefaultAccess(); err != nil || receipt != nil {
		t.Fatal("uninstall retained the group receipt", err)
	}
}
