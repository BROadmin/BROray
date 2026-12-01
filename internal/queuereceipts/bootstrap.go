// Package queuereceipts owns the one-time installer bootstrap of admission
// proof. The coordinator may load and update it, but never recreate it.
package queuereceipts

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
	"golang.org/x/sys/unix"
)

const ABI = 1
const File = "reserve-queue-receipts.v1.json"
const Marker = "reserve-queue-receipts.v1.required"
const Limit = 1 << 20

// 128 finished receipts, 64 queued requests and one running request.
const MaxEntries = 193

var ErrProof = errors.New("RESERVE_RECEIPTS_UNCONFIRMED")
var noncePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type MarkerState struct {
	SchemaVersion int    `json:"schemaVersion"`
	Identity      string `json:"identity"`
	LedgerSHA256  string `json:"ledgerSha256"`
}

func DecodeMarker(raw []byte) (MarkerState, error) {
	var m MarkerState
	value, err := strictjson.Decode(raw)
	fields, ok := value.(map[string]any)
	if err != nil || !ok || len(fields) != 3 || json.Unmarshal(raw, &m) != nil || m.SchemaVersion != ABI || !noncePattern.MatchString(m.Identity) || len(m.LedgerSHA256) != 64 {
		return m, ErrProof
	}
	if _, err = hex.DecodeString(m.LedgerSHA256); err != nil {
		return m, ErrProof
	}
	return m, nil
}
func EncodeMarker(identity string, ledger []byte) ([]byte, error) {
	if !noncePattern.MatchString(identity) {
		return nil, ErrProof
	}
	return json.Marshal(MarkerState{ABI, identity, digest(ledger)})
}

type Snapshot struct {
	Root     platform.Root
	Exists   bool
	Identity string
	parents  map[string]os.FileInfo
	files    map[string]os.FileInfo
	hashes   map[string]string
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func read(dir *os.File, name string) ([]byte, os.FileInfo, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > Limit {
		return nil, nil, ErrProof
	}
	b, err := io.ReadAll(io.LimitReader(f, Limit+1))
	if err != nil || int64(len(b)) != st.Size() {
		return nil, nil, ErrProof
	}
	other, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	current := os.NewFile(uintptr(other), name)
	defer current.Close()
	now, err := current.Stat()
	if err != nil || !os.SameFile(st, now) || st.Size() != now.Size() || !st.ModTime().Equal(now.ModTime()) {
		return nil, nil, ErrProof
	}
	return b, st, nil
}

func (s *Snapshot) open() (map[string]*os.File, error) {
	dirs := map[string]*os.File{}
	for _, path := range []string{s.Root.Dir, s.Root.Config(), s.Root.State()} {
		f, err := platform.OpenDirNoFollow(path)
		if err != nil {
			closeDirs(dirs)
			return nil, err
		}
		dirs[path] = f
		info, err := f.Stat()
		if err != nil {
			closeDirs(dirs)
			return nil, err
		}
		if old := s.parents[path]; old != nil && !os.SameFile(old, info) {
			closeDirs(dirs)
			return nil, ErrProof
		}
		if s.parents[path] == nil {
			s.parents[path] = info
		}
	}
	return dirs, nil
}
func closeDirs(dirs map[string]*os.File) {
	for _, f := range dirs {
		_ = f.Close()
	}
}
func (s *Snapshot) parentsMatch() bool {
	for p, old := range s.parents {
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || !os.SameFile(old, st) {
			return false
		}
	}
	return true
}

// Inspect refuses partial, non-regular or invalid proof. Both absent is only
// a migration observation; it is never permission to initialize from HTTP.
func Inspect(root platform.Root) (*Snapshot, error) {
	s := &Snapshot{Root: root, parents: map[string]os.FileInfo{}, files: map[string]os.FileInfo{}, hashes: map[string]string{}}
	dirs, err := s.open()
	if err != nil {
		return nil, err
	}
	defer closeDirs(dirs)
	marker, mi, me := read(dirs[root.Config()], Marker)
	data, fi, fe := read(dirs[root.State()], File)
	if errors.Is(me, unix.ENOENT) && errors.Is(fe, unix.ENOENT) {
		if !s.parentsMatch() {
			return nil, ErrProof
		}
		return s, nil
	}
	if me != nil || fe != nil || !s.parentsMatch() {
		return nil, ErrProof
	}
	m, err := DecodeMarker(marker)
	if err != nil || m.LedgerSHA256 != digest(data) {
		return nil, ErrProof
	}
	id := m.Identity
	value, err := strictjson.Decode(data)
	envelope, ok := value.(map[string]any)
	var raw struct {
		Payload json.RawMessage `json:"payload"`
		SHA256  string          `json:"sha256"`
	}
	if err != nil || !ok || len(envelope) != 2 || json.Unmarshal(data, &raw) != nil || digest(raw.Payload) != raw.SHA256 {
		return nil, ErrProof
	}
	if ValidatePayload(raw.Payload, id) != nil {
		return nil, ErrProof
	}
	s.Exists, s.Identity = true, id
	s.files[filepath.Join(root.Config(), Marker)], s.files[filepath.Join(root.State(), File)] = mi, fi
	s.hashes[filepath.Join(root.Config(), Marker)], s.hashes[filepath.Join(root.State(), File)] = digest(marker), digest(data)
	return s, nil
}

func (s *Snapshot) Unchanged() error {
	dirs, err := s.open()
	if err != nil {
		return err
	}
	defer closeDirs(dirs)
	for _, item := range []struct{ dir, name string }{{s.Root.Config(), Marker}, {s.Root.State(), File}} {
		path := filepath.Join(item.dir, item.name)
		b, info, e := read(dirs[item.dir], item.name)
		old := s.files[path]
		if old == nil {
			if !errors.Is(e, unix.ENOENT) {
				return ErrProof
			}
			continue
		}
		if e != nil || !os.SameFile(old, info) || digest(b) != s.hashes[path] {
			return ErrProof
		}
	}
	if !s.parentsMatch() {
		return ErrProof
	}
	return nil
}

// InitializeFresh is for an explicitly fresh disposable root or an installer
// holding the verified migration authority. It never replaces existing proof.
func InitializeFresh(root platform.Root) error {
	s, err := Inspect(root)
	if err != nil {
		return err
	}
	if s.Exists {
		return nil
	}
	return s.Initialize()
}
func (s *Snapshot) Initialize() error {
	if s.Exists {
		return s.Unchanged()
	}
	if err := s.Unchanged(); err != nil {
		return err
	}
	dirs, err := s.open()
	if err != nil {
		return err
	}
	defer closeDirs(dirs)
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	id := hex.EncodeToString(nonce[:])
	body, err := json.Marshal(struct {
		Schema   int    `json:"schemaVersion"`
		Identity string `json:"identity"`
		Entries  []any  `json:"entries"`
	}{ABI, id, []any{}})
	if err != nil {
		return err
	}
	raw, err := json.Marshal(struct {
		Payload json.RawMessage `json:"payload"`
		SHA256  string          `json:"sha256"`
	}{body, digest(body)})
	if err != nil {
		return err
	}
	marker, err := EncodeMarker(id, raw)
	if err != nil {
		return err
	}
	if err = platform.WriteNewRegularAtNoFollow(dirs[s.Root.Config()], Marker, marker, 0600); err != nil {
		return err
	}
	if !s.parentsMatch() {
		return ErrProof
	}
	if err = platform.WriteNewRegularAtNoFollow(dirs[s.Root.State()], File, raw, 0600); err != nil {
		return err
	}
	if !s.parentsMatch() {
		return ErrProof
	}
	confirmed, err := Inspect(s.Root)
	if err != nil || !confirmed.Exists || confirmed.Identity != id {
		return fmt.Errorf("%w: initialization not confirmed", ErrProof)
	}
	*s = *confirmed
	return nil
}
