package compat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/reserve"
	"golang.org/x/sys/unix"
)

const reserveReceiptsFile = queuereceipts.File
const reserveReceiptsMarker = queuereceipts.Marker
const reserveReceiptsLimit = queuereceipts.Limit
const reserveOutcomeUnknown = "REQUEST_OUTCOME_UNCONFIRMED"

var errReserveReceipts = errors.New("RESERVE_RECEIPTS_UNCONFIRMED")

type reserveReceiptEntry struct {
	Request          Request  `json:"request"`
	Nonces           []string `json:"nonces"`
	RecoveryResolved bool     `json:"recoveryResolved,omitempty"`
}
type reserveReceiptPayload struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Identity      string                `json:"identity"`
	Entries       []reserveReceiptEntry `json:"entries"`
}
type reserveReceiptEnvelope struct {
	Payload json.RawMessage `json:"payload"`
	SHA256  string          `json:"sha256"`
}

// This store proves admission, independently of transaction recovery. Loaded
// unfinished requests are receipts only: they never enter the worker again.
type reserveReceiptStore struct {
	root, state, config string
	parents             map[string]os.FileInfo
	marker, file        os.FileInfo
	markerSHA, fileSHA  string
	identity            string
	rows                []*Request
	aliases             map[string]*Request
	resolved            map[*Request]bool
	err                 error
}

func durableReserveRequest(r *Request) bool {
	return r != nil && r.Source == "USER" && reserveQueueAction(r.Action)
}

func nonceRegular(dir *os.File, name string) ([]byte, os.FileInfo, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > reserveReceiptsLimit {
		return nil, nil, errReserveReceipts
	}
	b, err := io.ReadAll(io.LimitReader(f, reserveReceiptsLimit+1))
	if err != nil || int64(len(b)) != st.Size() {
		return nil, nil, errReserveReceipts
	}
	otherFD, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	other := os.NewFile(uintptr(otherFD), name)
	defer other.Close()
	current, err := other.Stat()
	if err != nil || !os.SameFile(st, current) || st.Size() != current.Size() || !st.ModTime().Equal(current.ModTime()) {
		return nil, nil, errReserveReceipts
	}
	return b, st, nil
}

func (s *reserveReceiptStore) openParents() (map[string]*os.File, error) {
	dirs := map[string]*os.File{}
	for _, path := range []string{s.root, s.state, s.config} {
		f, err := platform.OpenDirNoFollow(path)
		if err != nil {
			closeNonceDirs(dirs)
			return nil, err
		}
		dirs[path] = f
		st, err := f.Stat()
		if err != nil {
			closeNonceDirs(dirs)
			return nil, err
		}
		if old := s.parents[path]; old != nil && !os.SameFile(old, st) {
			closeNonceDirs(dirs)
			return nil, errReserveReceipts
		}
		if s.parents[path] == nil {
			s.parents[path] = st
		}
	}
	return dirs, nil
}
func closeNonceDirs(dirs map[string]*os.File) {
	for _, f := range dirs {
		_ = f.Close()
	}
}
func (s *reserveReceiptStore) parentsMatch() bool {
	for path, old := range s.parents {
		st, err := os.Lstat(path)
		if err != nil || !st.IsDir() || !os.SameFile(old, st) {
			return false
		}
	}
	return true
}
func decodeNonceJSON(b []byte, target any) error {
	if _, err := strictjson.Decode(b); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(target)
}

func newReserveReceiptStore(root platform.Root) *reserveReceiptStore {
	s := &reserveReceiptStore{root: root.Dir, state: filepath.Join(root.Dir, "state"), config: root.Config(), parents: map[string]os.FileInfo{}, aliases: map[string]*Request{}, resolved: map[*Request]bool{}}
	dirs, err := s.openParents()
	if err != nil {
		s.err = err
		return s
	}
	defer closeNonceDirs(dirs)
	marker, mi, me := nonceRegular(dirs[s.config], reserveReceiptsMarker)
	raw, fi, fe := nonceRegular(dirs[s.state], reserveReceiptsFile)
	if errors.Is(me, unix.ENOENT) && errors.Is(fe, unix.ENOENT) {
		s.err = errReserveReceipts
		return s
	}
	if me != nil || fe != nil || !s.parentsMatch() {
		s.err = errReserveReceipts
		return s
	}
	mark, markerErr := queuereceipts.DecodeMarker(marker)
	identity := mark.Identity
	var envelope reserveReceiptEnvelope
	var payload reserveReceiptPayload
	if markerErr != nil || mark.LedgerSHA256 != SHA256Hex(raw) || !nonceRe.MatchString(identity) || decodeNonceJSON(raw, &envelope) != nil || SHA256Hex(envelope.Payload) != envelope.SHA256 || decodeNonceJSON(envelope.Payload, &payload) != nil || payload.SchemaVersion != 1 || payload.Identity != identity || len(payload.Entries) > receiptLimit+queueLimit+1 {
		s.err = errReserveReceipts
		return s
	}
	for _, entry := range payload.Entries {
		r := entry.Request
		if !durableReserveRequest(&r) || !nonceRe.MatchString(r.Nonce) || r.RequestID != "q-"+r.Nonce || r.InputHash != SHA256Hex([]byte(r.Action+"\n"+r.Target+"\n"+r.Source+"\n"+r.Context)) || len(r.Context) > 65536 || r.Seq < 1 || len(entry.Nonces) == 0 || len(entry.Nonces) > 4096 {
			s.err = errReserveReceipts
			return s
		}
		switch r.State {
		case "queued", "running", "completed", "failed", "cancelled":
		default:
			s.err = errReserveReceipts
			return s
		}
		unfinished := r.State == "queued" || r.State == "running"
		if unfinished {
			r.State, r.Stage, r.ErrorCode, r.Message = "failed", "finished", reserveOutcomeUnknown, "Предыдущий сеанс прерван. Запрос не выполняется повторно; сохраните диагностику и проверьте восстановление резервирования."
			r.WaitReason = "request_outcome_unconfirmed"
			r.FinishedAt = time.Now().UTC()
		}
		row := &r
		s.resolved[row] = entry.RecoveryResolved && !unfinished
		original := false
		for _, nonce := range entry.Nonces {
			if !nonceRe.MatchString(nonce) || s.aliases[nonce] != nil {
				s.err = errReserveReceipts
				return s
			}
			s.aliases[nonce] = row
			original = original || nonce == row.Nonce
		}
		if !original {
			s.err = errReserveReceipts
			return s
		}
		s.rows = append(s.rows, row)
	}
	if s.trimFinished() != nil {
		s.err = errReserveReceipts
		return s
	}
	s.identity, s.marker, s.file, s.markerSHA, s.fileSHA = identity, mi, fi, SHA256Hex(marker), SHA256Hex(raw)
	return s
}

func (s *reserveReceiptStore) unchanged(dirs map[string]*os.File) bool {
	if !s.parentsMatch() {
		return false
	}
	for _, item := range []struct {
		dir, name string
		info      os.FileInfo
		hash      string
	}{{s.config, reserveReceiptsMarker, s.marker, s.markerSHA}, {s.state, reserveReceiptsFile, s.file, s.fileSHA}} {
		b, st, err := nonceRegular(dirs[item.dir], item.name)
		if item.info == nil {
			if !errors.Is(err, unix.ENOENT) {
				return false
			}
			continue
		}
		if err != nil || !os.SameFile(item.info, st) || SHA256Hex(b) != item.hash {
			return false
		}
	}
	return true
}

func (s *reserveReceiptStore) persist() error {
	if s.err != nil {
		return s.err
	}
	dirs, err := s.openParents()
	if err != nil {
		return err
	}
	defer closeNonceDirs(dirs)
	// The lock is opened relative to the held state directory, never through
	// a newly substituted path. A second writer cannot overwrite our snapshot.
	lockFD, err := unix.Openat(int(dirs[s.state].Fd()), "reserve-queue-receipts.lock", unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	lock := os.NewFile(uintptr(lockFD), "reserve-queue-receipts.lock")
	defer lock.Close()
	st, err := lock.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != 0 {
		return errReserveReceipts
	}
	if err = unix.Flock(lockFD, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	defer unix.Flock(lockFD, unix.LOCK_UN)
	if !s.unchanged(dirs) {
		return errReserveReceipts
	}
	if s.marker == nil || s.file == nil {
		return errReserveReceipts
	}
	payload := reserveReceiptPayload{SchemaVersion: 1, Identity: s.identity}
	for _, r := range s.rows {
		if !durableReserveRequest(r) || !nonceRe.MatchString(r.Nonce) || r.RequestID != "q-"+r.Nonce || r.Seq < 1 || len(r.Context) > 65536 {
			return errReserveReceipts
		}
		entry := reserveReceiptEntry{Request: *r, RecoveryResolved: s.resolved[r]}
		for nonce, owner := range s.aliases {
			if owner == r {
				entry.Nonces = append(entry.Nonces, nonce)
			}
		}
		if len(entry.Nonces) == 0 || len(entry.Nonces) > 4096 {
			return errReserveReceipts
		}
		sort.Strings(entry.Nonces)
		payload.Entries = append(payload.Entries, entry)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if err := queuereceipts.ValidatePayload(body, s.identity); err != nil {
		return err
	}
	raw, err := json.Marshal(reserveReceiptEnvelope{Payload: body, SHA256: SHA256Hex(body)})
	if err != nil || len(raw) > reserveReceiptsLimit {
		return errReserveReceipts
	}
	newMarker, err := queuereceipts.EncodeMarker(s.identity, raw)
	if err != nil {
		return err
	}
	tmp := ".reserve-receipts-" + RandHex(16) + ".tmp"
	if err = platform.WriteNewRegularAtNoFollow(dirs[s.state], tmp, raw, 0600); err != nil {
		return err
	}
	_, tempInfo, err := nonceRegular(dirs[s.state], tmp)
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		if !renamed {
			_, info, e := nonceRegular(dirs[s.state], tmp)
			if e == nil && os.SameFile(info, tempInfo) {
				_ = unix.Unlinkat(int(dirs[s.state].Fd()), tmp, 0)
			}
		}
	}()
	markerTmp := ".reserve-receipts-marker-" + RandHex(16) + ".tmp"
	if err = platform.WriteNewRegularAtNoFollow(dirs[s.config], markerTmp, newMarker, 0600); err != nil {
		return err
	}
	_, markerTempInfo, err := nonceRegular(dirs[s.config], markerTmp)
	if err != nil {
		return err
	}
	markerRenamed := false
	defer func() {
		if !markerRenamed {
			_, info, e := nonceRegular(dirs[s.config], markerTmp)
			if e == nil && os.SameFile(info, markerTempInfo) {
				_ = unix.Unlinkat(int(dirs[s.config].Fd()), markerTmp, 0)
			}
		}
	}()
	if !s.unchanged(dirs) {
		return errReserveReceipts
	}
	if err = unix.Renameat(int(dirs[s.state].Fd()), tmp, int(dirs[s.state].Fd()), reserveReceiptsFile); err != nil {
		return err
	}
	renamed = true
	if err = dirs[s.state].Sync(); err != nil {
		return err
	}
	b, info, err := nonceRegular(dirs[s.state], reserveReceiptsFile)
	if err != nil || !os.SameFile(info, tempInfo) || !s.parentsMatch() || SHA256Hex(b) != SHA256Hex(raw) {
		return errReserveReceipts
	}
	oldMarker, oldInfo, err := nonceRegular(dirs[s.config], reserveReceiptsMarker)
	if err != nil || !os.SameFile(oldInfo, s.marker) || SHA256Hex(oldMarker) != s.markerSHA || !s.parentsMatch() {
		return errReserveReceipts
	}
	if err = unix.Renameat(int(dirs[s.config].Fd()), markerTmp, int(dirs[s.config].Fd()), reserveReceiptsMarker); err != nil {
		return err
	}
	markerRenamed = true
	if err = dirs[s.config].Sync(); err != nil {
		return err
	}
	confirmedMarker, markerInfo, err := nonceRegular(dirs[s.config], reserveReceiptsMarker)
	if err != nil || !os.SameFile(markerInfo, markerTempInfo) || SHA256Hex(confirmedMarker) != SHA256Hex(newMarker) || !s.parentsMatch() {
		return errReserveReceipts
	}
	confirmedFile, confirmedInfo, err := nonceRegular(dirs[s.state], reserveReceiptsFile)
	if err != nil || !os.SameFile(confirmedInfo, info) || SHA256Hex(confirmedFile) != SHA256Hex(raw) {
		return errReserveReceipts
	}
	s.file, s.fileSHA = info, SHA256Hex(b)
	s.marker, s.markerSHA = markerInfo, SHA256Hex(confirmedMarker)
	return nil
}

func (s *reserveReceiptStore) remember(r *Request, nonce string) error {
	if s.err != nil {
		return s.err
	}
	found := false
	for _, old := range s.rows {
		if old == r {
			found = true
			break
		}
	}
	if !found {
		s.rows = append(s.rows, r)
	} else if r.State != "queued" && r.State != "running" {
		// Retention follows completion order, including a request that waited
		// behind newer work. Never evict the receipt being completed now.
		for i, old := range s.rows {
			if old == r {
				s.rows = append(s.rows[:i], s.rows[i+1:]...)
				break
			}
		}
		s.rows = append(s.rows, r)
	}
	s.aliases[nonce] = r
	// Retain the existing bounded receipt window within this owner cohort.
	if err := s.trimFinished(); err != nil {
		s.err = err
		return err
	}
	if err := s.persist(); err != nil {
		s.err = fmt.Errorf("%w: %v", errReserveReceipts, err)
		return s.err
	}
	return nil
}

func (s *reserveReceiptStore) trimFinished() error {
	finished := 0
	for _, r := range s.rows {
		if r.State != "queued" && r.State != "running" {
			finished++
		}
	}
	for finished > receiptLimit {
		dropped := false
		for i, r := range s.rows {
			if r.State == "queued" || r.State == "running" || (receiptNeedsRecoveryRetention(r) && !s.resolved[r]) {
				continue
			}
			s.rows = append(s.rows[:i], s.rows[i+1:]...)
			delete(s.resolved, r)
			for nonce, owner := range s.aliases {
				if owner == r {
					delete(s.aliases, nonce)
				}
			}
			finished--
			dropped = true
			break
		}
		if !dropped {
			return errReserveReceipts
		}
	}
	return nil
}

func (c *Coordinator) ReserveReceiptsRecoveryRequired() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.reserveReceipts
	if s.err == nil {
		dirs, err := s.openParents()
		if err == nil {
			if !s.unchanged(dirs) {
				err = errReserveReceipts
			}
			closeNonceDirs(dirs)
		}
		if err != nil {
			s.err = fmt.Errorf("%w: %v", errReserveReceipts, err)
		}
	}
	return s.err != nil
}

func receiptNeedsRecoveryRetention(r *Request) bool {
	return r.ErrorCode == reserveOutcomeUnknown || r.ErrorCode == "RESERVE_TRANSACTION_RECOVERY_REQUIRED"
}

// Only eviction eligibility changes here. No owner, journal, process or
// transaction is repaired. TryLock avoids reversing the queue/global order.
func (c *Coordinator) resolveReceiptRetentionLocked() {
	s := c.reserveReceipts
	if s.err != nil {
		return
	}
	needed := false
	for _, r := range s.rows {
		if receiptNeedsRecoveryRetention(r) && !s.resolved[r] {
			needed = true
			break
		}
	}
	if !needed || !c.d.Lock.mu.TryLock() {
		return
	}
	defer c.d.Lock.mu.Unlock()
	g := c.d.Lock
	if g.cur != nil || g.ambiguous || g.externalBusyLocked() {
		return
	}
	if _, err := os.Lstat(g.file); !errors.Is(err, os.ErrNotExist) {
		return
	}
	selection, profile, err := reserve.PendingTransactions(context.Background(), c.d.Root)
	if err != nil || selection || profile || CheckSourceSyncWorkspaces(c.d.Root) != nil || reserve.CheckProbeWorkspaces(c.d.Root) != nil {
		return
	}
	for _, r := range s.rows {
		if receiptNeedsRecoveryRetention(r) {
			s.resolved[r] = true
		}
	}
}

// Called with the coordinator mutex before a protected cohort stage starts.
func (c *Coordinator) checkReserveReceiptLocked(r *Request) error {
	if !durableReserveRequest(r) {
		return nil
	}
	s := c.reserveReceipts
	if s.err != nil {
		r.ErrorCode, r.WaitReason = "RESERVE_RECEIPTS_UNCONFIRMED", "reserve_receipts_unconfirmed"
		r.Message = "Квитанции запросов не подтверждены. Сохраните диагностику; действие не выполнялось."
		return s.err
	}
	dirs, err := s.openParents()
	if err == nil {
		defer closeNonceDirs(dirs)
		if s.aliases[r.Nonce] != r || !s.unchanged(dirs) {
			err = errReserveReceipts
		}
	}
	if err != nil {
		s.err = fmt.Errorf("%w: %v", errReserveReceipts, err)
		r.ErrorCode = "RESERVE_RECEIPTS_UNCONFIRMED"
		r.WaitReason = "reserve_receipts_unconfirmed"
		r.Message = "Квитанции запросов не подтверждены. Сохраните диагностику; действие не выполнялось."
	}
	return err
}
