package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"syscall"

	"github.com/BROadmin/broray/internal/platform"
)

// Download fetches artifact a (URL relative to manifestURL) into dir,
// verifies size and SHA-256 and returns the path of the installer binary
// (dir/broray, mode 0755). A tarball is never unpacked as a whole: only
// the regular member a.Entry is extracted, so absolute paths, ".." and
// links inside the archive have no effect.
func (f *Fetcher) Download(ctx context.Context, a Artifact, manifestURL, dir string, progress func(done, total int64)) (string, error) {
	return f.download(ctx, a, manifestURL, dir, false, progress)
}

func checkRAM(dir string, needed int64) error {
	free, err := platform.ExecutableRAM(dir)
	if err != nil || free-platform.RAMReserve < needed {
		return fail(ErrSpaceRequired, err, "Недостаточно RAM для безопасной установки BROray. Рабочая версия сохранена.")
	}
	return nil
}

func (f *Fetcher) download(ctx context.Context, a Artifact, manifestURL, dir string, ram bool, progress func(done, total int64)) (string, error) {
	if ram {
		need := a.Size
		if a.Format == "tar.gz" {
			need += a.UnpackedSize
		}
		if err := checkRAM(dir, need); err != nil {
			return "", err
		}
	}
	u, err := resolve(manifestURL, a.URL)
	if err != nil {
		return "", fail(ErrArtifactInvalid, err, "Адрес установщика в манифесте недопустим.")
	}
	body, n, err := f.open(ctx, u)
	if err != nil {
		return "", fail(ErrDownloadFailed, err, "Не удалось скачать установщик новой версии.")
	}
	defer body.Close()
	if n >= 0 && n != a.Size {
		return "", fail(ErrDownloadSize, nil, "Размер установщика на сервере (%d байт) не совпадает с манифестом (%d байт).", n, a.Size)
	}
	part := filepath.Join(dir, "artifact.part")
	out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	pw := &progressWriter{total: a.Size, fn: progress}
	// One byte beyond the announced size is enough to detect an oversize body.
	got, err := io.Copy(io.MultiWriter(out, h, pw), io.LimitReader(body, a.Size+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fail(ErrDownloadFailed, err, "Скачивание установщика прервано.")
	}
	if got != a.Size {
		kind := "короче"
		if got > a.Size {
			kind = "длиннее"
		}
		return "", fail(ErrDownloadSize, nil, "Скачанный установщик %s ожидаемого: %d байт вместо %d.", kind, got, a.Size)
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), a.sha()) != 1 {
		return "", fail(ErrDownloadHash, nil, "SHA-256 скачанного установщика не совпадает с подписанным манифестом.")
	}
	bin := filepath.Join(dir, "broray")
	if a.Format == "tar.gz" {
		if ram {
			if err := checkRAM(dir, a.UnpackedSize); err != nil {
				return "", err
			}
		}
		if err := extractEntry(part, a.Entry, a.UnpackedSize, bin); err != nil {
			return "", fail(ErrArtifactInvalid, err, "Архив установщика повреждён или не содержит %s.", a.Entry)
		}
		if err := os.Remove(part); err != nil {
			return "", fail(ErrDownloadFailed, err, "Не удалось освободить место после распаковки установщика BROray.")
		}
	} else if err := os.Rename(part, bin); err != nil {
		return "", err
	}
	if err := os.Chmod(bin, 0o755); err != nil {
		return "", err
	}
	return bin, nil
}

type progressWriter struct {
	done, total int64
	fn          func(done, total int64)
	last        int64
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if p.fn != nil && (p.done-p.last >= 1<<20 || p.done >= p.total) {
		p.last = p.done
		p.fn(p.done, p.total)
	}
	return len(b), nil
}

func extractEntry(archive, entry string, size int64, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("entry %s not found", entry)
		}
		if err != nil {
			return err
		}
		if path.Clean(hdr.Name) != entry {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("entry %s is not a regular file", entry)
		}
		if hdr.Size != size {
			return fmt.Errorf("entry %s: %d bytes, manifest says %d", entry, hdr.Size, size)
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
		if err != nil {
			return err
		}
		n, err := io.Copy(out, io.LimitReader(tr, size+1))
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if n != size {
			return fmt.Errorf("entry %s truncated", entry)
		}
		return nil
	}
}

// SpaceMargin reserves room for filesystem overhead and small service writes.
const SpaceMargin = 8 << 20

type SpaceFilesystem struct {
	Paths          []string `json:"paths"`
	FreeBytes      uint64   `json:"freeBytes"`
	RequiredBytes  uint64   `json:"requiredBytes"`
	ShortfallBytes uint64   `json:"shortfallBytes"`
}

type SpaceReport struct {
	StorageMode string            `json:"storageMode,omitempty"`
	Status      string            `json:"status"`
	Filesystems []SpaceFilesystem `json:"filesystems,omitempty"`
}

type spaceRequest struct {
	dir   string
	files [2][]uint64 // download and extraction, then installation staging
}

func artifactSpaceFilesystems(root platform.Root, art Artifact, version string, reinstall bool) ([]SpaceFilesystem, error) {
	return planFilesystems(root, art, version, reinstall, false)
}

func planFilesystems(root platform.Root, art Artifact, version string, reinstall, ram bool) ([]SpaceFilesystem, error) {
	root.Dir = filepath.Clean(root.Dir)
	stagingDir := root.Versions()
	if reinstall {
		if !ValidVersion(version) {
			return nil, fmt.Errorf("invalid update staging version: %q", version)
		}
		stagingDir = filepath.Join(stagingDir, version)
	}
	temporary, err := existingSpaceDir(root.Tmp(), root.Dir)
	if err != nil {
		return nil, err
	}
	destination, err := existingSpaceDir(stagingDir, root.Dir)
	if err != nil {
		return nil, err
	}
	state, err := existingSpaceDir(root.State(), root.Dir)
	if err != nil {
		return nil, err
	}
	if art.Size <= 0 || art.InstalledSize() <= 0 {
		return nil, fmt.Errorf("invalid installer size")
	}
	installed := uint64(art.InstalledSize())
	working := spaceRequest{dir: temporary, files: [2][]uint64{{uint64(art.Size)}, {installed}}}
	if art.Format == "tar.gz" {
		working.files[0] = append(working.files[0], installed)
	}
	// The verified archive is removed before the installer stages the second
	// copy. The previous binary already occupies space at the start.
	requests := []spaceRequest{
		{dir: destination, files: [2][]uint64{nil, {installed}}},
		{dir: root.Dir}, {dir: state},
	}
	if !ram {
		return spaceFilesystems(append([]spaceRequest{working}, requests...))
	}
	disks, err := spaceFilesystems(requests)
	if err != nil {
		return nil, err
	}
	available, err := platform.ExecutableRAM("/tmp")
	if err != nil {
		return nil, err
	}
	var tmp syscall.Stat_t
	if err := syscall.Stat("/tmp", &tmp); err != nil {
		return nil, err
	}
	for _, d := range disks {
		var st syscall.Stat_t
		if err := syscall.Stat(d.Paths[0], &st); err != nil {
			return nil, err
		}
		if st.Dev == tmp.Dev {
			return nil, fmt.Errorf("RAM and target share capacity")
		}
	}
	working.dir = "/tmp"
	mem, err := spaceFilesystems([]spaceRequest{working})
	if err != nil {
		return nil, err
	}
	// RAMAvailable already limits tmpfs to its quota and handles unbounded ramfs.
	mem[0].FreeBytes = uint64(available)
	mem[0].RequiredBytes += uint64(platform.RAMReserve) - SpaceMargin
	mem[0].ShortfallBytes = max(mem[0].RequiredBytes, mem[0].FreeBytes) - mem[0].FreeBytes
	return append(disks, mem[0]), nil
}

// Missing staging directories will be created on their nearest existing
// parent within the BROray root. Never replace another filesystem's reading
// with the root's when the actual staging directory exists.
func existingSpaceDir(dir, root string) (string, error) {
	for dir != root {
		_, err := os.Stat(dir)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		dir = filepath.Dir(dir)
	}
	return root, nil
}

// InspectArtifactSpace computes an advisory snapshot without writing files.
// The launcher checks again before downloading the artifact.
func InspectArtifactSpace(root platform.Root, art Artifact, version string, reinstall bool) *SpaceReport {
	filesystems, err := artifactSpaceFilesystems(root, art, version, reinstall)
	if err != nil {
		return &SpaceReport{Status: "unknown"}
	}
	report := &SpaceReport{Status: "available", StorageMode: "disk", Filesystems: filesystems}
	if requireSpace(filesystems, nil) != nil {
		if alt, err := planFilesystems(root, art, version, reinstall, true); err == nil && requireSpace(alt, nil) == nil {
			report.Filesystems = alt
			report.StorageMode = "ram"
			return report
		}
	}
	for _, fs := range filesystems {
		if fs.ShortfallBytes > 0 {
			report.Status = "insufficient"
			break
		}
	}
	return report
}

// CheckSpace verifies, before anything is written, that each filesystem
// holding one of the directories has room for the bytes requested there
// plus SpaceMargin. Directories on the same filesystem add up.
func CheckSpace(need map[string]int64) error {
	requests := make([]spaceRequest, 0, len(need))
	for dir, bytes := range need {
		if bytes < 0 {
			return fmt.Errorf("invalid update staging size: %s", dir)
		}
		requests = append(requests, spaceRequest{dir: dir, files: [2][]uint64{{uint64(bytes)}, nil}})
	}
	return requireSpace(spaceFilesystems(requests))
}

func requireSpace(filesystems []SpaceFilesystem, err error) error {
	if err != nil {
		return err
	}
	for _, fs := range filesystems {
		if fs.ShortfallBytes > 0 {
			return fail(ErrSpaceRequired, nil, "Недостаточно места для обновления в %s: свободно %d МБ, нужно %d МБ. Освободите место (например, «Безопасная очистка») и повторите.",
				fs.Paths[0], fs.FreeBytes>>20, (fs.RequiredBytes+(1<<20)-1)>>20)
		}
	}
	return nil
}

func spaceFilesystems(requests []spaceRequest) ([]SpaceFilesystem, error) {
	type usage struct {
		SpaceFilesystem
		phases   [2]uint64
		fragment uint64
	}
	byDev := map[uint64]*usage{}
	for _, request := range requests {
		dir := request.dir
		var st syscall.Stat_t
		if err := syscall.Stat(dir, &st); err != nil {
			return nil, err
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			return nil, fmt.Errorf("invalid update staging directory: %s", dir)
		}
		dev := uint64(st.Dev)
		e := byDev[dev]
		if e == nil {
			var sf syscall.Statfs_t
			if err := syscall.Statfs(dir, &sf); err != nil {
				return nil, err
			}
			fragment := sf.Frsize
			if fragment <= 0 {
				fragment = sf.Bsize
			}
			if fragment <= 0 {
				return nil, fmt.Errorf("unknown allocation unit for update directory: %s", dir)
			}
			e = &usage{
				SpaceFilesystem: SpaceFilesystem{FreeBytes: uint64(sf.Bavail) * uint64(fragment)},
				fragment:        uint64(fragment),
			}
			byDev[dev] = e
		}
		if !slices.Contains(e.Paths, dir) {
			e.Paths = append(e.Paths, dir)
		}
		for i, files := range request.files {
			// A temporary installer and its staged copy allocate blocks
			// independently even when both reside on the same filesystem.
			for _, bytes := range files {
				if bytes != 0 {
					e.phases[i] += ((bytes-1)/e.fragment + 1) * e.fragment
				}
			}
		}
	}
	var result []SpaceFilesystem
	for _, e := range byDev {
		e.RequiredBytes = max(e.phases[0], e.phases[1]) + SpaceMargin
		if e.FreeBytes < e.RequiredBytes {
			e.ShortfallBytes = e.RequiredBytes - e.FreeBytes
		}
		sort.Strings(e.Paths)
		result = append(result, e.SpaceFilesystem)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Paths[0] < result[j].Paths[0] })
	return result, nil
}
