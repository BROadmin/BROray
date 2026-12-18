package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

func TestR11SeparateTemporaryVolume(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "size=32m"); err == syscall.EPERM {
		t.Skip("requires isolated mount capability")
	} else if err != nil {
		t.Fatal(err)
	}
	defer syscall.Unmount(dir, 0)
	root := platform.Root{Dir: dir}
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root.Versions()+"/3.5.13", 0700); err != nil {
		t.Fatal(err)
	}
	art := Artifact{Format: "tar.gz", Size: 7651109, UnpackedSize: 19595424}
	for _, same := range []bool{false, true} {
		report := InspectArtifactSpace(root, art, "3.5.13", same)
		if report.Status != "available" || len(report.Filesystems) != 2 || report.StorageMode != "ram" {
			t.Fatalf("no automatic RAM plan: %+v", report)
		}
	}
}

func TestR11DiskAndRefusal(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mount("tmpfs", dir, "tmpfs", syscall.MS_NOEXEC, "size=32m"); err == syscall.EPERM {
		t.Skip("requires isolated mount capability")
	} else if err != nil {
		t.Fatal(err)
	}
	defer syscall.Unmount(dir, 0)
	if _, err := platform.ExecutableRAM(dir); err == nil {
		t.Fatal("noexec accepted")
	}
	root := platform.Root{Dir: dir}
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root.Versions()+"/3.5.13", 0700); err != nil {
		t.Fatal(err)
	}
	a := Artifact{Format: "tar.gz", Size: 2 << 20, UnpackedSize: 6 << 20}
	if r := InspectArtifactSpace(root, a, "3.5.13", true); r.Status != "available" || r.StorageMode != "disk" {
		t.Fatalf("disk plan %+v", r)
	}
	a.UnpackedSize = 29 << 20
	if r := InspectArtifactSpace(root, a, "3.5.13", false); r.Status != "insufficient" {
		t.Fatalf("unsafe plan %+v", r)
	}
	if err := checkRAM("/tmp", 1<<50); err == nil {
		t.Fatal("accepted oversized archive")
	}
}

func TestR11RAMLauncherSignedArchive(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "size=14m"); err == syscall.EPERM {
		t.Skip("requires isolated mount capability")
	} else {
		must(err)
	}
	defer syscall.Unmount(dir, 0)
	root := platform.Root{Dir: dir}
	must(root.EnsureDirs())
	b := newBench(t)
	data := []byte("#!/bin/sh\ncase \"$0\" in /tmp/broray-update-*/broray) ;; *) exit 88;; esac\n" +
		"echo '{\"event\":\"result\",\"ok\":true,\"state\":\"committed\"}'\nexit 0\n#" + strings.Repeat("x", 4<<20))
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	entry := "broray-3.5.14-aarch64/broray"
	must(tw.WriteHeader(&tar.Header{Name: entry, Mode: 0755, Size: int64(len(data))}))
	_, err := tw.Write(data)
	must(err)
	must(tw.Close())
	must(gz.Close())
	art := b.artefact("installer.tar.gz", buf.Bytes())
	art.Format = "tar.gz"
	art.Entry = entry
	art.UnpackedSize = int64(len(data))
	url := b.publish(b.manifest(rel("3.5.14", map[string]Artifact{Platform(): art})), b.key)
	var output bytes.Buffer
	err = Apply(context.Background(), ApplyOptions{Root: root, Source: src(url), Current: "3.5.13", Now: func() time.Time { return testNow }, Progress: NewEmitter(&output, "launcher"), OperationID: "r11-ram"})
	if err != nil || !strings.Contains(output.String(), "RAM") {
		t.Fatalf("launcher: %v %s", err, output.String())
	}
}
