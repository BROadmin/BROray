package routes

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDelete3514UntrustedPlan(t *testing.T) {
	for _, bad := range []string{"trailing", "object", "directory", "empty", "symlink", "duplicate-owner", "registry-trailing"} {
		t.Run(bad, func(t *testing.T) {
			env, _ := newPublicCatalogFixture(t)
			env.installBundle("wikipedia")
			before := env.r.running()
			path := filepath.Join(env.e.catalogDir("wikipedia"), "export-plan.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch bad {
			case "directory", "symlink":
				if err = os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if bad == "directory" {
					err = os.Mkdir(path, 0700)
				} else {
					err = os.Symlink("missing", path)
				}
			case "object":
				err = os.WriteFile(path, []byte("{}"), 0600)
			case "trailing":
				err = os.WriteFile(path, append(raw, '{'), 0600)
			case "empty":
				err = os.WriteFile(path, nil, 0600)
			case "registry-trailing":
				p := env.e.globalRegistryFile()
				b, e := os.ReadFile(p)
				if e != nil {
					t.Fatal(e)
				}
				err = os.WriteFile(p, append(b, '{'), 0600)
			case "duplicate-owner":
				reg, ok := readObj(env.e.globalRegistryFile())
				if !ok {
					t.Fatal("no registry")
				}
				routes := anyList(reg["routes"])
				reg["routes"] = append(routes, routes[0])
				err = writeObj(env.e.globalRegistryFile(), reg)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := env.e.uninstallRoutes(context.Background()); err == nil || !slices.Equal(before, env.r.running()) || len(env.e.installedBundles()) != 1 {
				t.Fatalf("unsafe delete, error=%v", err)
			}
		})
	}
}

func TestDelete3514LargePlan(t *testing.T) {
	env, _ := newPublicCatalogFixture(t)
	env.installBundle("wikipedia")
	path := filepath.Join(env.e.catalogDir("wikipedia"), "export-plan.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, append(raw, bytes.Repeat([]byte(" "), 2<<20)...), 0600); err != nil {
		t.Fatal(err)
	}
	if err = env.e.uninstallRoutes(context.Background()); err != nil {
		t.Fatal(err)
	}
}
