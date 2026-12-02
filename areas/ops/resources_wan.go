package ops

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BROadmin/broray/internal/keenetic"
)

type wanValue struct {
	DownloadMbps float64   `json:"downloadMbps"`
	UploadMbps   float64   `json:"uploadMbps"`
	CheckedAt    time.Time `json:"checkedAt"`
	Stale        bool      `json:"stale,omitempty"`
}

type wanGeneration struct {
	ifindex     uint64
	carrier     uint64
	haveCarrier bool
}

type wanSample struct {
	interfaceID keenetic.WANInterface
	generation  wanGeneration
	rx, tx      uint64
	at          time.Time
}

func (a *area) collectWAN(ctx context.Context) {
	if a.d.App == nil || a.d.App.T == nil {
		return
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	iface, err := keenetic.NewNDMC().ActiveWANInterface(probe, a.d.App.T)
	if err != nil {
		a.resources.observeWAN(nil, !errors.Is(err, keenetic.ErrWANUnverified))
		return
	}
	reading, err := a.readWANKernel(iface)
	if probe.Err() != nil {
		a.resources.observeWAN(nil, true)
		return
	}
	a.resources.observeWAN(reading, err != nil)
}

func (s *resourceSampler) observeWAN(next *wanSample, failedRead bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.wanBaseline
	s.wanBaseline = next
	if failedRead && s.last.WAN != nil {
		stale := *s.last.WAN
		stale.Stale = true
		s.last.WAN = &stale
		return
	}
	s.last.WAN = nil
	if next == nil || previous == nil || next.interfaceID != previous.interfaceID || next.generation != previous.generation ||
		next.rx < previous.rx || next.tx < previous.tx {
		return
	}
	interval := next.at.Sub(previous.at)
	if interval < time.Second || interval > snapshotFresh*time.Second {
		return
	}
	mbps := 8 / (interval.Seconds() * 1e6)
	s.last.WAN = &wanValue{DownloadMbps: float64(next.rx-previous.rx) * mbps,
		UploadMbps: float64(next.tx-previous.tx) * mbps, CheckedAt: next.at}
}

func (a *area) readWANKernel(iface keenetic.WANInterface) (*wanSample, error) {
	name := iface.SystemName
	defaultDevice, err := kernelDefaultDevice()
	if err != nil || defaultDevice != name {
		return nil, err
	}
	start, err := kernelWANGeneration(name)
	if err != nil {
		return nil, err
	}
	stats, err := os.Open("/proc/net/dev")
	if err != nil {
		return nil, err
	}
	defer stats.Close()
	rx, tx, ok := readWANCounters(stats, name)
	if !ok {
		return nil, errors.New("WAN device counters unavailable")
	}
	at := a.now()
	end, err := kernelWANGeneration(name)
	if err != nil || start != end {
		return nil, err
	}
	confirmed, err := kernelDefaultDevice()
	if err != nil || confirmed != name {
		return nil, err
	}
	return &wanSample{interfaceID: iface, generation: end, rx: rx, tx: tx, at: at}, nil
}

func kernelWANGeneration(name string) (wanGeneration, error) {
	dir := filepath.Join("/sys/class/net", name)
	data, err := os.ReadFile(filepath.Join(dir, "ifindex"))
	if err != nil {
		return wanGeneration{}, err
	}
	index, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
	if err != nil || index == 0 {
		return wanGeneration{}, errors.New("WAN device index unconfirmed")
	}
	generation := wanGeneration{ifindex: index}
	data, err = os.ReadFile(filepath.Join(dir, "carrier_changes"))
	if errors.Is(err, os.ErrNotExist) {
		return generation, nil
	}
	if err != nil {
		return wanGeneration{}, err
	}
	generation.carrier, err = strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	generation.haveCarrier = err == nil
	return generation, err
}

func kernelDefaultDevice() (string, error) {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return "", err
	}
	defer file.Close()
	return readWANDefault(file)
}

func readWANDefault(input io.Reader) (string, error) {
	limited := &io.LimitedReader{R: input, N: 2 << 20}
	scanner := bufio.NewScanner(limited)
	var device string
	for scanner.Scan() {
		row := strings.Fields(scanner.Text())
		if len(row) < 8 || row[1] != "00000000" || row[7] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(row[3], 16, 32)
		if err != nil {
			return "", err
		}
		if flags&1 == 0 || flags&0x200 != 0 { // RTF_UP and RTF_REJECT
			continue
		}
		if device != "" && row[0] != device {
			return "", nil
		}
		device = row[0]
	}
	if limited.N == 0 {
		return "", errors.New("WAN route table exceeded read limit")
	}
	return device, scanner.Err()
}

func readWANCounters(input io.Reader, device string) (rx, tx uint64, ok bool) {
	limited := &io.LimitedReader{R: input, N: 128 << 10}
	scanner := bufio.NewScanner(limited)
	for scanner.Scan() {
		name, counters, have := strings.Cut(scanner.Text(), ":")
		if !have || strings.TrimSpace(name) != device {
			continue
		}
		fields := strings.Fields(counters)
		if ok || len(fields) != 16 {
			return 0, 0, false
		}
		var rxErr, txErr error
		rx, rxErr = strconv.ParseUint(fields[0], 10, 64)
		tx, txErr = strconv.ParseUint(fields[8], 10, 64)
		if rxErr != nil || txErr != nil {
			return 0, 0, false
		}
		ok = true
	}
	return rx, tx, ok && limited.N > 0 && scanner.Err() == nil
}
