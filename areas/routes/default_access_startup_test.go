package routes

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/BROadmin/broray/internal/keenetic"
)

func legacyDefaultAccessFixture(iface string) *nativeDomainRecord {
	domains := []string{"api.brovibe.cloud", "github.com", "impdomain.com"}
	return &nativeDomainRecord{
		Group: defaultAccessGroup, Description: defaultAccessDescription, Interface: iface, Phase: "enabled",
		Preview: nativeDomainPreview{
			ID: defaultAccessID, Revision: "builtin", Hash: premiumListHash(domains),
			nativeDomainContent: nativeDomainContent{Domains: domains},
		},
		Binding: &keenetic.DomainRouteBinding{
			Group: defaultAccessGroup, Interface: iface, Index: "00112233445566778899aabbccddeeff", Auto: true, Reject: true,
		},
	}
}

func TestRouteSetupDoesNotManageDefaultAccess(t *testing.T) {
	for _, name := range []string{"fresh", "existing"} {
		t.Run(name, func(t *testing.T) {
			env := newEnv(t)
			path := env.e.defaultAccessPath()
			var before []byte
			if name == "existing" {
				if err := saveNativeDomainRecord(path, legacyDefaultAccessFixture(env.e.managedInterface())); err != nil {
					t.Fatal(err)
				}
				var err error
				before, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env.d.Ctx = ctx
			if err := setup(env.d); err != nil {
				t.Fatal(err)
			}
			data := env.mustOK(env.get("/api/routes/native-domain-apply.cgi"))
			if state, exists := data["defaultAccess"]; exists {
				t.Errorf("automatic default access is still reported: %v", state)
			}
			if held, ok := env.d.Lock.Current(); ok {
				t.Errorf("route setup held the operation fence: %s", held.Action)
			}
			after, err := os.ReadFile(path)
			if before == nil {
				if !os.IsNotExist(err) {
					t.Fatalf("fresh setup unexpectedly read a default access receipt: %v", err)
				}
			} else if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("startup changed the existing default access receipt: %v", err)
			}
		})
	}
}
