package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

func TestScheduleWindowLocalDayAndBoundary(t *testing.T) {
	for _, test := range []struct{ start, end, civil, day string }{
		{"01:00", "02:00", "2026-12-01T00:59:59+03:00", ""},
		{"01:00", "02:00", "2026-12-01T01:00:00+03:00", "2026-12-01"},
		{"01:00", "02:00", "2026-12-01T02:00:00+03:00", ""},
		{"23:30", "01:15", "2027-01-01T01:14:59+03:00", "2026-12-31"},
		{"23:30", "01:15", "2027-01-01T01:15:00+03:00", ""},
		{"02:00", "03:00", "2026-10-25T02:30:00+02:00", "2026-10-25"},
		{"02:00", "03:00", "2026-10-25T02:30:00+01:00", "2026-10-25"},
	} {
		civil, err := time.Parse(time.RFC3339, test.civil)
		if err != nil {
			t.Fatal(err)
		}
		s := ScheduleSettings{Mode: ScheduleInstall, WindowStart: test.start, WindowEnd: test.end}
		if got := s.ActiveDay(civil); got != test.day {
			t.Errorf("window %s–%s at %s: got %q want %q", test.start, test.end, test.civil, got, test.day)
		}
	}
}

type scheduleStageObserver func([]byte) (int, error)

func (s scheduleStageObserver) Write(data []byte) (int, error) { return s(data) }

func TestScheduledApplyRevalidatesAndPersistsOnlyAcceptedAttempt(t *testing.T) {
	for _, test := range []struct{ name, code string }{
		{"rollback", "UPDATE_HEALTH_FAILED"},
		{"closed-before-handoff", ErrScheduleClosed},
		{"disabled-during-download", ErrScheduleChanged},
		{"preferences-locked", ErrBusy},
		{"manifest-expired", ErrManifestExpired},
		{"changed-manifest", ErrManifestChanged},
		{"same-number", ErrScheduleInvalid},
		{"clock-unconfirmed", ErrClockUnset},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := newBench(t)
			t.Cleanup(TrustExtra(TrustedKey{Name: "schedule-stable-fixture", PublicKey: b.key.Public().Encode(), Channels: []string{"stable"}}))
			root := platform.Root{Dir: t.TempDir()}
			if err := root.EnsureDirs(); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\n" + `test -s "$BRORAY_ROOT/state/auto-update-attempt.v1-3.5.1.json" || exit 9
echo '{"event":"result","ok":false,"state":"rolled-back","code":"UPDATE_HEALTH_FAILED","message":"Rollback fixture"}'
exit 1
`
			artifact := b.artefact("installer.sh", []byte(script))
			manifest := b.manifest(rel("3.5.1", map[string]Artifact{Platform(): artifact}))
			manifest.Channel = "stable"
			url := b.publish(manifest, b.key)
			cfg := platform.DefaultConfig()
			cfg.Update.Channel, cfg.Update.ChannelURL = "stable", url
			if err := platform.SaveConfig(root, cfg); err != nil {
				t.Fatal(err)
			}
			initial, err := ReadSchedule(root)
			if err != nil {
				t.Fatal(err)
			}
			s, err := SaveSchedule(root, initial.Revision, ScheduleSettings{Mode: ScheduleInstall, WindowStart: "12:00", WindowEnd: "12:30"})
			if err != nil {
				t.Fatal(err)
			}
			source, err := SourceFrom(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			checked, err := check(t, source, testNow)
			if err != nil {
				t.Fatal(err)
			}
			settings := &ScheduledApply{Revision: s.Revision, Day: testNow.Format(localDay), Clock: func(context.Context) (time.Time, error) {
				return testNow, nil
			}}
			current, digest := "3.5.0", checked.SHA256
			switch test.name {
			case "same-number":
				current = "3.5.1-r1"
			case "changed-manifest":
				manifest.Releases[0].Notes = "Changed after check"
				b.publish(manifest, b.key)
			case "clock-unconfirmed":
				settings.Clock = func(context.Context) (time.Time, error) { return time.Time{}, errors.New("NTP unavailable") }
			}
			wall := testNow
			var l *platform.Lock
			changed := false
			emitter := NewEmitter(scheduleStageObserver(func(data []byte) (int, error) {
				if changed || !strings.Contains(string(data), `"stage":"verify"`) {
					return len(data), nil
				}
				changed = true
				switch test.name {
				case "closed-before-handoff":
					settings.Clock = func(context.Context) (time.Time, error) { return testNow.Add(30 * time.Minute), nil }
				case "disabled-during-download":
					if _, err := SaveSchedule(root, s.Revision, ScheduleSettings{Mode: ScheduleOff}); err != nil {
						t.Fatal(err)
					}
				case "preferences-locked":
					l, err = lockSchedule(root)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = l.Release() })
				case "manifest-expired":
					wall = testNow.Add(48 * time.Hour)
				}
				return len(data), nil
			}), "schedule-test")
			options := ApplyOptions{Root: root, Source: source, Current: current, Version: "3.5.1", OperationID: "update-test",
				ExpectedManifestSHA256: digest, Now: func() time.Time { return wall }, Progress: emitter, Scheduled: settings}
			wantCode(t, Apply(context.Background(), options), test.code)
			if test.name == "rollback" {
				wantCode(t, CheckScheduleAttempt(root, "03.5.1-r2"), ErrScheduleAttempt)
				wantCode(t, CheckScheduleAttempt(root, "3.5.2"), "")
				options.Progress = nil
				wantCode(t, Apply(context.Background(), options), ErrScheduleAttempt)
			} else if _, err := os.Stat(filepath.Join(root.State(), "auto-update-attempt.v1-3.5.1.json")); !os.IsNotExist(err) {
				t.Fatalf("pre-handoff refusal consumed the release: %v", err)
			}
		})
	}
}
