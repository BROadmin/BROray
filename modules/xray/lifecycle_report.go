package xray

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/BROadmin/broray/internal/platform"
	"golang.org/x/sys/unix"
)

const lifecycleFile = "xray-lifecycle.json"

const (
	StopRequested  = "explicit_stop"
	StopRestart    = "restart"
	StopShutdown   = "daemon_shutdown"
	StopDeactivate = "server_deactivation"
	StopCoreChange = "core_maintenance"
	StopConfig     = "configuration_change"
	StopUninstall  = "broray_uninstall"
)

type lifecycleEvent struct {
	At              time.Time `json:"at"`
	DaemonStartedAt time.Time `json:"daemonStartedAt"`
	Source          string    `json:"source"`
	Phase           string    `json:"phase"`
	Result          string    `json:"result"`
	Reason          string    `json:"reason,omitempty"`
	ExitCode        *int      `json:"exitCode,omitempty"`
	Signal          int       `json:"signal,omitempty"`
}

type LifecycleReport struct {
	SchemaVersion   int             `json:"schemaVersion"`
	DaemonStartedAt time.Time       `json:"daemonStartedAt"`
	Boot            *lifecycleEvent `json:"boot,omitempty"`
	LastLaunch      *lifecycleEvent `json:"lastLaunch,omitempty"`
	LastStop        *lifecycleEvent `json:"lastStop,omitempty"`
	LastExit        *lifecycleEvent `json:"lastUnexpectedExit,omitempty"`
	Storage         string          `json:"storage"`
}

var bootReasons = []string{
	"checking_prerequisites", "waiting_for_core_install", "maintenance", "recovery_required", "binary_missing", "config_missing",
	"no_active_server", "prerequisite_read_failed", "already_running", "waiting_for_clock",
	"config_validation_failed", "profile_stopped", "process_start_failed", "process_not_running", "cancelled",
}

func validStopSource(source string) bool {
	return slices.Contains([]string{StopRequested, StopRestart, StopShutdown, StopDeactivate,
		StopCoreChange, StopConfig, StopUninstall, "guarded_change", "guarded_stop"}, source)
}

func validLifecycleReport(report LifecycleReport) bool {
	if report.SchemaVersion != 1 {
		return false
	}
	if e := report.Boot; e != nil && (e.Source != "boot" || e.Phase != "autostart" ||
		!slices.Contains([]string{"pending", "skipped", "failed", "running"}, e.Result) ||
		e.Reason != "" && !slices.Contains(bootReasons, e.Reason)) {
		return false
	}
	if e := report.LastLaunch; e != nil && (!slices.Contains([]string{"boot", "explicit_start", "guarded_change", "supervisor_retry"}, e.Source) ||
		!slices.Contains([]string{"config_validation", "profile_guard", "config_file", "binary", "child_guard", "reserve_control", "spawn"}, e.Phase) ||
		!slices.Contains([]string{"spawned", "failed"}, e.Result) || e.Reason != "") {
		return false
	}
	if e := report.LastStop; e != nil && (!validStopSource(e.Source) || e.Phase != "reap" ||
		!slices.Contains([]string{"stopped", "unconfirmed"}, e.Result) || e.Reason != "") {
		return false
	}
	if e := report.LastExit; e != nil && (e.Source != "child" || e.Phase != "reap" ||
		!slices.Contains([]string{"exited", "unconfirmed"}, e.Result) || e.Reason != "") {
		return false
	}
	return true
}

func readLifecycle(path string, report *LifecycleReport) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	const limit = 4096
	if !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("invalid Xray lifecycle file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit || json.Unmarshal(data, report) != nil || !validLifecycleReport(*report) {
		return errors.New("invalid Xray lifecycle data")
	}
	return nil
}

func (p *Process) lifecycleReportLocked() *LifecycleReport {
	if p.diagnostics == nil {
		var report LifecycleReport
		if err := readLifecycle(filepath.Join(p.root.State(), lifecycleFile), &report); err != nil {
			report = LifecycleReport{SchemaVersion: 1, Storage: "missing"}
			if !os.IsNotExist(err) {
				report.Storage = "read_failed"
			}
		} else {
			report.Storage = "saved"
		}
		report.DaemonStartedAt = p.daemonStartedAt
		p.diagnostics = &report
	}
	return p.diagnostics
}

func (p *Process) LifecycleReport() LifecycleReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	return *p.lifecycleReportLocked()
}

func (p *Process) DiagnosticState() (RuntimeSnapshot, LifecycleReport) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runtimeSnapshotLocked(), *p.lifecycleReportLocked()
}

func (p *Process) recordLifecycleLocked(kind string, event lifecycleEvent) {
	if p.daemonStartedAt.IsZero() { // Private probe supervisors do not write lifecycle diagnostics.
		return
	}
	event.At, event.DaemonStartedAt = time.Now().UTC(), p.daemonStartedAt
	report := p.lifecycleReportLocked()
	switch kind {
	case "boot":
		report.Boot = &event
	case "launch":
		report.LastLaunch = &event
	case "stop":
		report.LastStop = &event
	case "exit":
		report.LastExit = &event
	}
	report.Storage = "saved"
	if err := platform.WriteJSONAtomic(filepath.Join(p.root.State(), lifecycleFile), report, 0o600); err != nil {
		report.Storage = "write_failed"
	}
}

// RecordBootDecision records a decision in the area that owns the boot checks.
func (p *Process) RecordBootDecision(result, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recordLifecycleLocked("boot", lifecycleEvent{Source: "boot", Phase: "autostart", Result: result, Reason: reason})
}

func (p *Process) RecordValidationFailure(boot bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	source := "explicit_start"
	if boot {
		source = "boot"
	}
	p.recordLifecycleLocked("launch", lifecycleEvent{Source: source, Phase: "config_validation", Result: "failed"})
}

func (p *Process) recordStopTimeout(c *child, source string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == c && !c.reported {
		if c.stopSource != "" {
			source = c.stopSource
		}
		p.recordLifecycleLocked("stop", lifecycleEvent{Source: source, Phase: "reap", Result: "unconfirmed"})
	}
}

// Stop can return as soon as done closes, before wait clears cur. Either path
// records the same reaped child under mu before the daemon can exit.
func (p *Process) completeStopReport(c *child) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == c {
		p.recordReapLocked(c)
	}
}

func (p *Process) recordReapLocked(c *child) {
	if c.reported {
		return
	}
	c.reported = true
	event := lifecycleEvent{Source: "child", Phase: "reap", Result: "unconfirmed"}
	kind := "exit"
	if c.stopSource != "" {
		kind, event.Source = "stop", c.stopSource
	}
	if c.cmd.ProcessState != nil && c.cmd.ProcessState.Pid() == c.cmd.Process.Pid {
		event.Result = "exited"
		if kind == "stop" {
			event.Result = "stopped"
		}
		status, ok := c.cmd.ProcessState.Sys().(syscall.WaitStatus)
		if ok && status.Signaled() {
			event.Signal = int(status.Signal())
		} else if code := c.cmd.ProcessState.ExitCode(); code >= 0 {
			event.ExitCode = &code
		}
	}
	p.recordLifecycleLocked(kind, event)
}
