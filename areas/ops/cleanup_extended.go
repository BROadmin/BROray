package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/update"
	"github.com/BROadmin/broray/modules/geodata"
)

// Only expired, reproducible dashboard snapshots. Never traverse the service
// state, recovery, queue, server quality or operation event directories.
func (a *area) expiredSnapshots(lines *[]cleanupLine) {
	for _, name := range homeModules {
		path := a.snapshotPath(name)
		var items []cleanupLine
		a.candidate(&items, "service", path)
		if len(items) != 1 || items[0].kind != "file" || items[0].size > 4<<20 {
			continue
		}
		st, err := os.Lstat(path)
		if err != nil || !a.isOld(st, 0) {
			continue
		}
		data, err := platform.ReadRegularNoFollow(path)
		var h struct {
			SchemaVersion int
			Module        string
			CapturedEpoch int64
			Data          json.RawMessage
		}
		if err == nil && json.Unmarshal(data, &h) == nil && h.SchemaVersion == 1 && h.Module == name && len(h.Data) > 0 && h.CapturedEpoch > 0 && h.CapturedEpoch < a.now().Unix()-86400 {
			a.addPinnedCleanup(lines, items[0])
		}
	}
}

// Current and failed updater runs remain available for diagnosis.
func (a *area) completedUpdates(lines *[]cleanupLine) {
	dir := a.d.Path("state", "update")
	page := a.page.snapshot()
	for _, path := range a.globs([]string{"data/state/update/*.jsonl"}) {
		name := filepath.Base(path)
		id := strings.TrimSuffix(name, ".jsonl")
		if !updateLogName.MatchString(name) || page != nil && page.OperationID == id {
			continue
		}
		var items []cleanupLine
		a.candidate(&items, "updates", path)
		if len(items) != 1 || items[0].kind != "file" || items[0].size > 2<<20 {
			continue
		}
		st, e := os.Lstat(path)
		if e != nil || !a.isOld(st, 0) {
			continue
		}
		b, e := platform.ReadRegularNoFollow(path)
		if e != nil || len(b) == 0 || b[len(b)-1] != '\n' {
			continue
		}
		b = bytes.TrimSpace(b)
		var ev update.Event
		if json.Unmarshal(b[bytes.LastIndexByte(b, '\n')+1:], &ev) != nil || ev.Event != "result" || ev.OK == nil || !*ev.OK || ev.State != "committed" || (ev.Source != "launcher" && ev.Source != "recover") {
			continue
		}
		log := filepath.Join(dir, id+".log")
		if info, err := os.Lstat(log); err == nil && info.Mode().IsRegular() && a.isOld(info, 0) {
			a.candidate(&items, "updates", log)
		}
		for _, item := range items {
			a.addPinnedCleanup(lines, item)
		}
	}
}

func (a *area) trimGeodata(ctx context.Context, line cleanupLine) error {
	store, err := geodata.Open(filepath.Join(a.d.Root.Runtime(), geodata.AssetDirectory))
	if err != nil {
		return err
	}
	defer store.Close()
	return store.TrimHistory(ctx, geodata.HistoryPlan{Identity: line.identity, Bytes: line.size})
}
