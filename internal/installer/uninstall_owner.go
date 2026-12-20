package installer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
)

type uninstallOwnerKey struct{}
type uninstallOwner struct {
	file   *os.File
	digest string
}

// WithUninstallOwner passes the descriptor inherited from this operation's
// daemon, never a path retrieved from a previous installation.
func WithUninstallOwner(ctx context.Context, file *os.File, digest string) context.Context {
	return context.WithValue(ctx, uninstallOwnerKey{}, uninstallOwner{file, digest})
}

var errUninstallOwner = errors.New("UNINSTALL_OWNER_UNCONFIRMED: сохранена блокировка операции, проверьте журнал установщика")

func captureUninstallOwner(ctx context.Context, root platform.Root, live bool) (*updateFence, error) {
	owner, handed := ctx.Value(uninstallOwnerKey{}).(uninstallOwner)
	path := filepath.Join(root.Run(), "global-operation.json")
	st, b, err := readHandoffFile(path)
	if !handed && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !handed || !live || owner.file == nil {
		return nil, errUninstallOwner
	}
	pin, err := owner.file.Stat()
	sum := sha256.Sum256(b)
	if err != nil || !os.SameFile(st, pin) || hex.EncodeToString(sum[:]) != owner.digest {
		return nil, errUninstallOwner
	}
	var h struct {
		Scope     string    `json:"scope"`
		Action    string    `json:"action"`
		Pending   bool      `json:"pending"`
		Resumable bool      `json:"resumable"`
		StartedAt time.Time `json:"startedAt"`
		UpdatedAt time.Time `json:"updatedAt"`
	}
	v, err := strictjson.Decode(b)
	fields, _ := v.(map[string]any)
	if err != nil || len(fields) != 6 || fields["pending"] != false || fields["resumable"] != false || json.Unmarshal(b, &h) != nil || h.Scope != "system" || h.Action != "uninstall" || h.StartedAt.IsZero() || h.UpdatedAt.Before(h.StartedAt) {
		return nil, errUninstallOwner
	}
	return &updateFence{path: path, info: st, hash: sum}, nil
}

func verifyUninstallOwner(root platform.Root, daemon, installer *platform.Lock, f *updateFence) error {
	if !daemon.Owns(root.DaemonLock()) || !installer.Owns(root.InstallerLock()) {
		return errUninstallOwner
	}
	st, b, err := readHandoffFile(filepath.Join(root.Run(), "global-operation.json"))
	if f == nil && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if f == nil || err != nil || !os.SameFile(st, f.info) || sha256.Sum256(b) != f.hash {
		return errUninstallOwner
	}
	return nil
}
