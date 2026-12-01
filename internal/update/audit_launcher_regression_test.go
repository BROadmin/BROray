package update

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

func TestAuditExpectedManifestRejectsNewSignedSameVersion(t *testing.T) {
	b := newBench(t)
	first := b.artefact("first.sh", []byte("#!/bin/sh\necho '{\"event\":\"result\",\"ok\":true,\"state\":\"committed\"}'\n"))
	second := b.artefact("second.sh", []byte("#!/bin/sh\n# independently signed replacement\necho '{\"event\":\"result\",\"ok\":true,\"state\":\"committed\"}'\n"))
	url := b.publish(b.manifest(rel("3.5.10", map[string]Artifact{Platform(): first})), b.key)
	checked, err := check(t, src(url), testNow)
	if err != nil {
		t.Fatal(err)
	}
	b.publish(b.manifest(rel("3.5.10", map[string]Artifact{Platform(): second})), b.key)
	root := platform.Root{Dir: t.TempDir()}
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	options := ApplyOptions{Root: root, Source: src(url), Current: "3.5.10", Reinstall: true, Now: func() time.Time { return testNow }}
	if field := reflect.ValueOf(&options).Elem().FieldByName("ExpectedManifestSHA256"); field.IsValid() {
		field.SetString(checked.SHA256)
	}
	wantCode(t, Apply(context.Background(), options), "UPDATE_MANIFEST_CHANGED")
}
