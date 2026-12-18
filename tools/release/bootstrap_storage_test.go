package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestR11BootstrapPlan(t *testing.T) {
	for _, tc := range []struct {
		name          string
		opt, ram, tmp int
		flags, expect string
	}{
		{"disk", 100000, 1000, 1000, "rw", "/opt"},
		{"ram", 65000, 95000, 95000, "rw", "/tmp"},
		{"quota", 65000, 95000, 18000, "rw", ""},
		{"reserve", 65000, 54000, 95000, "rw", ""},
		{"target", 61000, 95000, 95000, "rw", ""},
		{"noexec", 65000, 95000, 95000, "rw,noexec", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(dir+"/mounts", []byte("tmpfs /tmp tmpfs "+tc.flags+" 0 0\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir+"/meminfo", []byte(fmt.Sprintf("MemAvailable: %d kB\n", tc.ram)), 0600); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf(`set -eu
fail(){ echo "$1"; exit 1; }
df(){ case "$2" in /tmp) k=%d;; *) k=%d;; esac; echo "dev 100000 10 $k 1%% /"; }
mktemp(){ echo "$2"; }
size=7651109
unpacked=19595424
`, tc.tmp, tc.opt) + strings.ReplaceAll(bootstrapStorage, "/proc/", dir+"/") + "\necho \"stage=$stage\""
			b, err := exec.Command("/bin/sh", "-c", script).CombinedOutput()
			if (err == nil) != (tc.expect != "") || tc.expect != "" && !strings.Contains(string(b), "stage="+tc.expect+"/broray-package.") {
				t.Fatalf("%v %s", err, b)
			}
		})
	}
}
