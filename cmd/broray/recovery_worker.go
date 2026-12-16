package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	keeneticArea "github.com/BROadmin/broray/areas/keenetic"
	"github.com/BROadmin/broray/areas/subscriptions"
	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/internal/update"
	"github.com/BROadmin/broray/modules/reserve"
	"golang.org/x/sys/unix"
)

var errOperatorPlan = errors.New("RECOVERY_PLAN_UNCONFIRMED")

type operatorImage struct {
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Device   uint64 `json:"device"`
	Inode    uint64 `json:"inode"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}
type operatorPlan struct {
	SchemaVersion int                                       `json:"schemaVersion"`
	ToolVersion   string                                    `json:"toolVersion"`
	ToolRevision  string                                    `json:"toolRevision"`
	Action        string                                    `json:"action"`
	JournalID     string                                    `json:"journalId"`
	CurrentTarget string                                    `json:"currentTarget"`
	Images        []operatorImage                           `json:"images"`
	SourceRefresh *subscriptions.SourceRefreshRecoveryProof `json:"sourceRefresh,omitempty"`
	Hash          string                                    `json:"planHash"`
	currentPath   string
	currentSHA    string
}

func validRecoveryHex(s string, n int) bool {
	if len(s) != n || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Images are bounded and opened below retained nofollow parents. Identity
// changes are part of the plan hash even when replacement bytes are equal.
func operatorProof(path, name string, limit int64, capture ...io.Writer) (operatorImage, error) {
	var image operatorImage
	parent, err := platform.OpenDirNoFollow(filepath.Dir(path))
	if err != nil {
		return image, err
	}
	defer parent.Close()
	parentInfo, err := parent.Stat()
	if err != nil {
		return image, err
	}
	fd, err := unix.Openat(int(parent.Fd()), filepath.Base(path), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return image, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	before, err := file.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() > limit {
		return image, errOperatorPlan
	}
	if name == "installed-binary" {
		if before.Mode().Perm()&0111 == 0 {
			return image, errOperatorPlan
		}
		binary, e := elf.NewFile(file)
		if e != nil {
			return image, errOperatorPlan
		}
		machines := map[string]elf.Machine{"arm64": elf.EM_AARCH64, "arm": elf.EM_ARM, "mips": elf.EM_MIPS, "mipsle": elf.EM_MIPS}
		machine, ok := machines[runtime.GOARCH]
		if !ok || binary.Machine != machine {
			return image, errOperatorPlan
		}
		if _, e = file.Seek(0, 0); e != nil {
			return image, e
		}
	}
	hash := sha256.New()
	var output io.Writer = hash
	if len(capture) > 1 {
		return image, errOperatorPlan
	}
	if len(capture) == 1 {
		output = io.MultiWriter(hash, capture[0])
	}
	count, err := io.Copy(output, io.LimitReader(file, limit+1))
	if err != nil || count != before.Size() || count > limit {
		return image, errOperatorPlan
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return image, errOperatorPlan
	}
	visible, err := platform.OpenDirNoFollow(filepath.Dir(path))
	if err != nil {
		return image, err
	}
	defer visible.Close()
	now, err := visible.Stat()
	if err != nil || !os.SameFile(parentInfo, now) {
		return image, errOperatorPlan
	}
	var native unix.Stat_t
	if err = unix.Fstat(fd, &native); err != nil {
		return image, err
	}
	image = operatorImage{Name: name, SHA256: hex.EncodeToString(hash.Sum(nil)), Device: uint64(native.Dev), Inode: uint64(native.Ino), Size: count, Modified: before.ModTime().UnixNano()}
	return image, nil
}

func inspectOperatorRecovery(ctx context.Context, root platform.Root) (operatorPlan, error) {
	return inspectOperatorRecoveryImage(ctx, root, false)
}

func inspectOperatorRecoveryImage(ctx context.Context, root platform.Root, previousBinary bool) (operatorPlan, error) {
	var plan operatorPlan
	plan.SchemaVersion, plan.ToolVersion, plan.ToolRevision = 1, app.Version, app.Revision
	holder, ownerImage, err := readOperatorRecoveryOwner(root)
	if err != nil {
		return plan, err
	}
	if holder.Action == compat.SourceRefreshAction && !previousBinary {
		return inspectSourceRefreshOperatorPlan(ctx, root, plan, holder, ownerImage)
	}
	if !validOperatorRecoveryOwner(holder) {
		return plan, errOperatorPlan
	}
	if holder.Action != compat.ReserveModeAction && holder.Action != compat.ReserveSelectAction && holder.Action != compat.ReserveSwitchAction {
		return plan, errOperatorPlan
	}
	selection, profile, err := reserve.PendingTransactions(ctx, root)
	if err != nil || !selection || profile {
		return plan, errOperatorPlan
	}
	if reserve.CheckProbeWorkspaces(root) != nil || compat.CheckSourceSyncWorkspaces(root) != nil {
		return plan, errOperatorPlan
	}
	journal, err := reserve.OpenTransactionJournal(root)
	if err != nil {
		return plan, err
	}
	record, readErr := journal.Read(ctx)
	journal.Close()
	if readErr != nil {
		return plan, readErr
	}
	authority := compat.ReserveRecoveryAuthority{Action: holder.Action, Check: func() error { return nil }}
	if authority.ValidateIntent(record) != nil {
		return plan, errOperatorPlan
	}
	target, err := os.Readlink(root.Current())
	if err != nil {
		return plan, err
	}
	version := filepath.Base(target)
	if !update.ValidVersion(version) || target != filepath.Join("versions", version) {
		return plan, errOperatorPlan
	}
	plan.Action, plan.JournalID, plan.CurrentTarget = holder.Action, record.ID, target
	plan.Images = append(plan.Images, ownerImage)
	binaryName := "broray"
	if previousBinary {
		binaryName = "broray.old"
	}
	plan.currentPath = filepath.Join(root.Dir, target, binaryName)
	files := []struct {
		name, path string
		limit      int64
	}{
		{"journal", filepath.Join(root.Config(), reserve.TransactionJournalFile), 4 << 20},
		{"xray-config", root.XrayConfig(), 4 << 20}, {"native-receipt", filepath.Join(root.Data(), "config", "interface.json"), 64 << 10},
		{"preferences", filepath.Join(root.Data(), "config", "system", "server-reserve.json"), 4096},
		{"active-selection", filepath.Join(root.Data(), "config", "active-server"), 4096},
		{"application-config", root.ConfigFile(), 1 << 20}, {"installed-binary", plan.currentPath, 128 << 20},
	}
	for _, file := range files {
		var captured bytes.Buffer
		var image operatorImage
		var e error
		if file.name == "journal" {
			image, e = operatorProof(file.path, file.name, file.limit, &captured)
		} else {
			image, e = operatorProof(file.path, file.name, file.limit)
		}
		if e != nil {
			return operatorPlan{}, e
		}
		if file.name == "journal" {
			var observed reserve.TransactionRecord
			if json.Unmarshal(captured.Bytes(), &observed) != nil || !reflect.DeepEqual(observed, record) {
				return operatorPlan{}, errOperatorPlan
			}
		}
		plan.Images = append(plan.Images, image)
		if file.name == "installed-binary" {
			plan.currentSHA = image.SHA256
		}
	}
	return hashOperatorPlan(plan)
}

func readOperatorRecoveryOwner(root platform.Root) (compat.Holder, operatorImage, error) {
	var holder compat.Holder
	var ownerBytes bytes.Buffer
	image, err := operatorProof(filepath.Join(root.Run(), "global-operation.json"), "owner", 64<<10, &ownerBytes)
	if err != nil {
		return holder, image, err
	}
	value, err := strictjson.Decode(ownerBytes.Bytes())
	fields, ok := value.(map[string]any)
	if err != nil || !ok {
		return holder, image, errOperatorPlan
	}
	decoder := json.NewDecoder(&ownerBytes)
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&holder); err != nil {
		return holder, image, errOperatorPlan
	}
	for _, field := range fields {
		if field == nil {
			return holder, image, errOperatorPlan
		}
	}
	return holder, image, nil
}

func validOperatorRecoveryOwner(holder compat.Holder) bool {
	return holder.Scope == "operations" && holder.BundleID == compat.ReserveOperationTarget && holder.Pending &&
		holder.DaemonOwnedReserve && !holder.Resumable && !holder.DaemonOwnedXray && !holder.DaemonOwnedPolicy &&
		!holder.StartedAt.IsZero() && !holder.UpdatedAt.IsZero()
}

func hashOperatorPlan(plan operatorPlan) (operatorPlan, error) {
	body, err := json.Marshal(plan)
	if err != nil {
		return operatorPlan{}, err
	}
	sum := sha256.Sum256(body)
	plan.Hash = hex.EncodeToString(sum[:])
	return plan, nil
}

func stopOperatorDaemon(root platform.Root, timeout time.Duration) (*platform.Lock, bool, error) {
	guard, err := platform.TryLockNoFollow(root.DaemonLock())
	if err == nil {
		return guard, false, nil
	}
	if !errors.Is(err, platform.ErrLocked) {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	stopErr := control.Shutdown(ctx, root)
	cancel()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		guard, err = platform.TryLockNoFollow(root.DaemonLock())
		if err == nil {
			return guard, true, nil
		}
		if !errors.Is(err, platform.ErrLocked) {
			return nil, true, err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, true, errors.Join(errOperatorPlan, stopErr, err)
}

// continueStoppedOperatorRecovery runs no queue stages and starts no Xray.
// Every native write checks the same worker, daemon, owner and pinned journal.
func continueStoppedOperatorRecovery(ctx context.Context, d *compat.Deps, worker *platform.Lock, checks ...func() error) error {
	return d.Lock.ReconcileDaemonReserveChecked(d.Root, d.DaemonGuard, true, func(authority compat.ReserveRecoveryAuthority) error {
		ownerCheck := authority.Check
		authority.Check = func() error {
			if !worker.Owns(filepath.Join(d.Root.Run(), "operator-recovery.lock")) {
				return errOperatorPlan
			}
			for _, check := range checks {
				if err := check(); err != nil {
					return err
				}
			}
			return ownerCheck()
		}
		return reserve.RecoverRequiredTransactionChecked(compat.WithFence(ctx), d.Root, d.DaemonGuard, reserve.RecoveryAuthority{Check: authority.Check, ValidateIntent: authority.ValidateIntent,
			Restore: func(ctx context.Context, record reserve.TransactionRecord, current []byte, check func() error) error {
				return keeneticArea.RestoreReserveInterface(ctx, d, d.DaemonGuard, record, current, check)
			}})
	})
}

func repairOperatorRecovery(root platform.Root, expected, nonce string, restart bool) (result error) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	if prior, found, readErr := compat.ReadProtectedRequestReceipt(root, nonce); readErr == nil && found {
		if prior.Context != "operator-recovery:v1:"+expected {
			return errOperatorPlan
		}
		if prior.WaitReason == "operator_recovery_finished" && prior.State == "completed" {
			return nil
		}
		if prior.WaitReason != "operator_recovery_admitted" {
			return errors.New("RECOVERY_PREVIOUS_OUTCOME_UNCONFIRMED")
		}
	}
	if err := ordinaryRecoveryAllowed(root); err != nil {
		return err
	}
	plan, err := inspectOperatorRecovery(ctx, root)
	if err != nil || plan.Hash != expected {
		return errOperatorPlan
	}
	if err = installer.CheckRecoveryReceipts(root, plan.currentPath, plan.currentSHA); err != nil {
		return err
	}
	abi, err := installer.RecoveryReceiptABI(plan.currentPath, plan.currentSHA)
	if err != nil {
		return err
	}
	if abi < 1 {
		return errors.New("RECOVERY_LEGACY_CODE_UPGRADE_REQUIRED")
	}
	cfg, err := platform.LoadConfig(root)
	if err != nil {
		return err
	}
	installerGuard, err := platform.TryLockNoFollow(root.InstallerLock())
	if err != nil {
		return err
	}
	defer installerGuard.Release()
	launcherGuard, err := platform.TryLockNoFollow(root.LauncherLock())
	if err != nil {
		return err
	}
	defer launcherGuard.Release()
	if err := ordinaryRecoveryAllowed(root); err != nil {
		return err
	}
	check, err := inspectOperatorRecovery(ctx, root)
	if err != nil || check.Hash != expected {
		return errOperatorPlan
	}
	// Another accepted attempt can become claimed while this process is
	// starting. Recheck under both exclusions before any service interruption.
	if prior, found, readErr := compat.ReadProtectedRequestReceipt(root, nonce); readErr == nil && found {
		if prior.Context != "operator-recovery:v1:"+expected {
			return errOperatorPlan
		}
		if prior.WaitReason == "operator_recovery_finished" && prior.State == "completed" {
			return nil
		}
		if prior.WaitReason != "operator_recovery_admitted" {
			return errors.New("RECOVERY_PREVIOUS_OUTCOME_UNCONFIRMED")
		}
	}
	daemon, wasRunning, err := stopOperatorDaemon(root, 95*time.Second)
	if err != nil {
		return err
	}
	defer daemon.Release()
	a := app.New(root, cfg, log.New(os.Stderr, "recovery: ", log.LstdFlags))
	d := compat.NewDeps(ctx, a)
	d.DaemonGuard = daemon
	defer func() {
		if result != nil && wasRunning && daemon.Owns(root.DaemonLock()) {
			_ = launcherGuard.Release()
			_ = installerGuard.Release()
			management, cancelManagement := context.WithCancel(context.Background())
			defer cancelManagement()
			d.Ctx = management
			configureOperatorRecovery(d)
			_ = runRecoveryConsole(context.Background(), a, d, "OPERATOR_RECOVERY_UNCONFIRMED", result)
		}
	}()
	worker, err := platform.TryLockNoFollow(filepath.Join(root.Run(), "operator-recovery.lock"))
	if err != nil {
		return err
	}
	defer worker.Release()
	check, err = inspectOperatorRecovery(ctx, root)
	if err != nil || check.Hash != expected {
		return errOperatorPlan
	}
	if err = installer.InitializeRecoveryReceipts(root, plan.currentPath, plan.currentSHA, daemon, installerGuard, launcherGuard); err != nil {
		return err
	}
	d = compat.NewDeps(ctx, a)
	d.DaemonGuard = daemon
	if _, _, err = d.Queue.AdmitOperatorRecovery(plan.Action, expected, nonce); err != nil {
		return err
	}
	err = d.Queue.ContinueOperatorRecovery(ctx, plan.Action, expected, nonce, func(ctx context.Context) error {
		// Claim is already durable. Only then release the exclusions which
		// the domain must acquire itself. A duplicate cannot stop us again.
		if err := launcherGuard.Release(); err != nil {
			return err
		}
		if err := installerGuard.Release(); err != nil {
			return err
		}
		if plan.SourceRefresh != nil {
			return continueStoppedSourceRefresh(ctx, d, worker, plan)
		}
		return continueStoppedOperatorRecovery(ctx, d, worker)
	})
	if err != nil {
		return err
	}
	if restart {
		if err = daemon.Release(); err != nil {
			return err
		}
		return runOperatorStart(root)
	}
	return nil
}

func runOperatorStart(root platform.Root) error {
	// The stock start entry point retains its normal lifecycle checks.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, filepath.Join(root.Current(), "broray"), "start")
	command.Env = append(os.Environ(), "BRORAY_ROOT="+root.Dir)
	command.Dir = "/"
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Run(); err != nil {
		return fmt.Errorf("RECOVERY_START_UNCONFIRMED: %w", err)
	}
	return nil
}

func runOperatorRecovery(root platform.Root, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: broray recovery plan | repair --plan HASH --nonce HEX32 --confirm [--restart] | upgrade --plan HASH --nonce HEX32 --confirm [--channel CHANNEL] | confirm-rollback --plan-file PATH --journal-file PATH --installed-sha HASH --nonce HEX32 --confirm")
		return 2
	}
	if args[0] == "confirm-rollback" {
		return runConfirmMaintenanceRollback(root, args[1:])
	}
	if args[0] == "plan" && len(args) == 1 {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		plan, err := inspectOperatorRecovery(ctx, root)
		printJSON(map[string]any{"ok": err == nil, "plan": plan, "error": errString(err)})
		return boolExit(err == nil)
	}
	if args[0] == "status" {
		flags := flag.NewFlagSet("recovery status", flag.ContinueOnError)
		nonce := flags.String("nonce", "", "repair nonce")
		if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || !validRecoveryHex(*nonce, 32) {
			return 2
		}
		data, err := readOperatorStatus(root, *nonce)
		printJSON(map[string]any{"ok": err == nil, "data": data, "error": errString(err)})
		return boolExit(err == nil)
	}
	if args[0] == "upgrade" {
		return runLegacyRecoveryUpgrade(root, args[1:])
	}
	if args[0] != "repair" {
		return 2
	}
	flags := flag.NewFlagSet("recovery repair", flag.ContinueOnError)
	plan := flags.String("plan", "", "exact plan hash")
	nonce := flags.String("nonce", "", "repair request nonce")
	confirmed := flags.Bool("confirm", false, "allow controlled service interruption")
	restart := flags.Bool("restart", false, "stock start after confirmed rollback")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || !*confirmed || !validRecoveryHex(*plan, 64) || !validRecoveryHex(*nonce, 32) {
		return 2
	}
	err := repairOperatorRecovery(root, *plan, *nonce, *restart)
	printJSON(map[string]any{"ok": err == nil, "error": errString(err), "nonce": *nonce, "originalActionResubmitted": false})
	return boolExit(err == nil)
}
