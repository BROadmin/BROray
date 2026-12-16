package servers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestBalancedPendingSourceSameTagTrafficAndRollback(t *testing.T) {
	for _, mode := range []struct {
		name               string
		useReserve, revert bool
	}{
		{"ordinary-apply", false, false}, {"ordinary-rollback", false, true},
		{"reserve-apply", true, false}, {"reserve-rollback", true, true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			previous := balancedPendingSource(t, "A")
			candidate := balancedPendingSource(t, "B")
			f, description := reserveModeQueueFromRuntime(t, newReserveRuntimeFixtureWithLinks(t, previous, candidate))
			f.e.d.Svc.KeeneticPreviewOrdinaryDescription = func(name string) (string, error) {
				return "BROray - " + name, nil
			}
			main := commitFixtureTarget(t, f).Upstream
			if mode.useReserve {
				writeReserveAutomatic(t, f.e, f.plan.node.ID, f.backup, true)
				snapshot, err := f.process.ReplaceIfCurrent(f.ctx, f.process.RuntimeSnapshot(), func() error {
					return platform.WriteFileAtomic(f.e.d.Root.XrayConfig(), f.plan.config, 0600)
				})
				if err != nil {
					t.Fatal(err)
				}
				*description = "BROray - mix"
				ready := waitPendingSourceReady(f.ctx, func() bool { return f.process.RuntimeSnapshot() == snapshot }, func() bool {
					identity, err := reserve.CaptureProcess(snapshot.PID, f.e.d.Root.XrayBinary())
					if err != nil {
						return false
					}
					_, err = reserve.VerifyListener(identity, main)
					return err == nil
				})
				if !ready {
					t.Fatal("reserve fixture did not bind its main listener")
				}
			}
			original := openBalancedPendingFlows(t, main)
			if tcp, udp := original.Markers(t); tcp != "A" || udp != "A" {
				t.Fatalf("previous graph had wrong exits: TCP=%q UDP=%q", tcp, udp)
			}

			id := f.plan.node.ID
			before := f.process.RuntimeSnapshot()
			configPath := f.e.d.Root.XrayConfig()
			beforeConfig := readBalancedPendingFile(t, configPath)
			beforePreferences := readBalancedPendingFile(t, reservePreferencesFile(f.e.d))
			source := map[string]any{"type": "subscription", "subscriptionId": "refresh-source"}
			previousRecord, err := ReadRecord(f.e.d, id)
			if err != nil {
				t.Fatal(err)
			}
			previousRecord["source"] = source
			if err := WriteRecord(f.e.d, previousRecord); err != nil {
				t.Fatal(err)
			}
			oldRecordBytes := readBalancedPendingFile(t, RecordPath(f.e.d, id))
			staged, err := ParseLink(candidate, id, source)
			if err != nil {
				t.Fatal(err)
			}
			if err := WriteRecord(f.e.d, staged); err != nil {
				t.Fatal(err)
			}
			stagedBytes := readBalancedPendingFile(t, RecordPath(f.e.d, id))

			var witnesses []string
			probe := func(ctx context.Context, target reserve.ProbeTarget) reserve.ProbeOutcome {
				started := time.Now()
				proof, err := reserve.VerifyProbeTarget(target)
				if err != nil {
					t.Fatal(err)
				}
				marker, err := reserveHotPayload(ctx, target.Endpoint)
				if err != nil {
					t.Fatal(err)
				}
				witnesses = append(witnesses, marker)
				verdict := "healthy"
				if mode.revert && marker == "B" {
					verdict = "unhealthy"
				}
				return reserve.ProbeOutcome{Verdict: verdict, Identity: proof, StartedAt: started, FinishedAt: time.Now()}
			}
			err = f.e.s.applyPendingSourceProfile(f.ctx, compat.SourceProfileApply{
				SourceID: "refresh-source", ServerID: id, PreviousName: "A", ConfigSHA256: compat.SHA256Hex(beforeConfig),
				CandidateSHA256: compat.SHA256Hex(stagedBytes), PreviousRecord: oldRecordBytes,
			}, nil, probe)
			after := f.process.RuntimeSnapshot()
			restored := bytes.Equal(readBalancedPendingFile(t, configPath), beforeConfig)
			expected := "B"
			if mode.revert {
				expected = "A"
				expectedWitnesses := []string{"B"}
				if mode.useReserve {
					expectedWitnesses = append(expectedWitnesses, "A")
				}
				if err == nil || !restored || after.Generation != before.Generation+2 || !slices.Equal(witnesses, expectedWitnesses) {
					t.Fatalf("previous graph not restored: %v witnesses=%v", err, witnesses)
				}
			} else if err != nil || restored || after.Generation != before.Generation+1 || len(witnesses) != 1 || witnesses[0] != "B" {
				t.Fatalf("changed endpoint not confirmed: %v witnesses=%v", err, witnesses)
			}
			if pending, err := reserve.TransactionPending(f.ctx, f.e.d.Root); err != nil || pending {
				t.Fatalf("settled source update retained recovery journal: %t %v", pending, err)
			}
			if ActiveID(f.e.d) != id || !bytes.Equal(readBalancedPendingFile(t, reservePreferencesFile(f.e.d)), beforePreferences) {
				t.Fatal("source update replaced the selected profile ID or reserve settings")
			}

			if _, err := original.TCPMarker(); err == nil {
				t.Fatal("pre-update TCP stream survived replacing its owned runtime")
			}
			var controlByte [1]byte
			_ = original.udpControl.SetDeadline(time.Now().Add(time.Second))
			if _, err := original.udpControl.Read(controlByte[:]); err == nil {
				t.Fatal("pre-update UDP control connection survived replacing its owned runtime")
			}
			if packet, err := original.UDPMarker(); err == nil && packet != expected {
				t.Fatalf("pre-update UDP source port still routed through an old exit: %q", packet)
			}
			current := openBalancedPendingFlows(t, main)
			if tcp, udp := current.Markers(t); tcp != expected || udp != expected {
				t.Fatalf("fresh flows expected exit %q, TCP=%q UDP=%q", expected, tcp, udp)
			}
		})
	}
}

func readBalancedPendingFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func balancedPendingSource(t *testing.T, marker string) string {
	t.Helper()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, marker)
	}))
	t.Cleanup(target.Close)
	packets, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var data [64]byte
		for {
			_, from, err := packets.ReadFromUDP(data[:])
			if err != nil {
				return
			}
			_, _ = packets.WriteToUDP([]byte(marker), from)
		}
	}()
	t.Cleanup(func() { _ = packets.Close(); <-done })
	const uuid = "00000000-0000-4000-8000-000000000001"
	host := netip.MustParseAddr("127.0.0.1")
	port := freeTCP(t)
	tcpAddr := target.Listener.Addr().(*net.TCPAddr).AddrPort()
	udpAddr := packets.LocalAddr().(*net.UDPAddr).AddrPort()
	peer := map[string]any{"inbounds": []any{map[string]any{
		"listen": host.String(), "port": port, "protocol": "vless",
		"settings": map[string]any{"decryption": "none", "clients": []any{map[string]any{"id": uuid}}},
	}}, "outbounds": []any{map[string]any{"tag": "drop", "protocol": "blackhole"},
		balancedPendingRedirect("tcp", tcpAddr), balancedPendingRedirect("udp", udpAddr)},
		"routing": map[string]any{"rules": []any{
			map[string]any{"type": "field", "network": "tcp", "outboundTag": "tcp"},
			map[string]any{"type": "field", "network": "udp", "outboundTag": "udp"},
		}}}
	raw, err := Marshal(peer)
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/peer.json"
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, os.Getenv("BRORAY_XRAY_BIN"), "run", "-c", path)
	if err := command.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = command.Wait() })
	address := netip.AddrPortFrom(host, uint16(port)).String()
	for until := time.Now().Add(4 * time.Second); ; {
		conn, err := net.DialTimeout("tcp4", address, 150*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			break
		}
		if !time.Now().Before(until) {
			t.Fatal("owned VLESS peer did not bind", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	fixed := map[string]any{"tag": "retained-tag", "protocol": "vless",
		"settings": map[string]any{"vnext": []any{map[string]any{"address": host.String(), "port": port,
			"users": []any{map[string]any{"id": uuid, "encryption": "none"}}}}},
		"streamSettings": map[string]any{"network": "raw", "security": "none"}}
	profile := map[string]any{"remarks": "A", "outbounds": []any{map[string]any{"tag": "drop", "protocol": "blackhole"}, fixed},
		"routing": map[string]any{
			"balancers": []any{map[string]any{"tag": "rotation", "selector": []any{"retained-tag"}, "strategy": map[string]any{"type": "roundRobin"}}},
			"rules":     []any{map[string]any{"type": "field", "inboundTag": []any{"socks"}, "balancerTag": "rotation"}},
		}}
	raw, err = Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func balancedPendingRedirect(network string, target netip.AddrPort) map[string]any {
	return map[string]any{"tag": network, "protocol": "freedom", "settings": map[string]any{"redirect": target.String(),
		"finalRules": []any{map[string]any{"action": "allow", "network": network, "ip": []string{"127.0.0.1/32"},
			"port": strconv.Itoa(int(target.Port()))}, map[string]any{"action": "block", "network": "tcp,udp"}}}}
}

type balancedPendingFlows struct {
	tcp, udpControl, packet net.Conn
	tcpReader               *bufio.Reader
}

func openBalancedPendingFlows(t *testing.T, endpoint netip.AddrPort) *balancedPendingFlows {
	t.Helper()
	tcp, _ := dialBalancedPendingSOCKS(t, endpoint, 1, []byte{127, 0, 0, 28, 1, 187})
	control, associate := dialBalancedPendingSOCKS(t, endpoint, 3, make([]byte, 6))
	packet, err := net.DialTimeout("udp4", associate.String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = packet.Close() })
	return &balancedPendingFlows{tcp: tcp, udpControl: control, packet: packet, tcpReader: bufio.NewReader(tcp)}
}

func dialBalancedPendingSOCKS(t *testing.T, endpoint netip.AddrPort, command byte, dest []byte) (net.Conn, netip.AddrPort) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", endpoint.String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		t.Fatal(err)
	}
	var response [10]byte
	if _, err := io.ReadFull(conn, response[:2]); err != nil || response[0] != 5 || response[1] != 0 {
		t.Fatalf("SOCKS authentication response: %v", err)
	}
	if _, err := conn.Write(append([]byte{5, command, 0, 1}, dest...)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, response[:]); err != nil || response[0] != 5 || response[1] != 0 || response[3] != 1 {
		t.Fatalf("SOCKS command response: %v", err)
	}
	address := netip.AddrFrom4([4]byte(response[4:8]))
	if address.IsUnspecified() {
		address = endpoint.Addr()
	}
	return conn, netip.AddrPortFrom(address, binary.BigEndian.Uint16(response[8:]))
}

func (flow *balancedPendingFlows) Markers(t *testing.T) (string, string) {
	t.Helper()
	tcp, err := flow.TCPMarker()
	if err != nil {
		t.Fatal("TCP marker:", err)
	}
	udp, err := flow.UDPMarker()
	if err != nil {
		t.Fatal("UDP marker:", err)
	}
	return tcp, udp
}

func (flow *balancedPendingFlows) TCPMarker() (string, error) {
	_ = flow.tcp.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.WriteString(flow.tcp, "GET / HTTP/1.1\r\nHost: 127.0.0.28\r\nConnection: keep-alive\r\n\r\n"); err != nil {
		return "", err
	}
	response, err := http.ReadResponse(flow.tcpReader, nil)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 8))
	return string(data), err
}

func (flow *balancedPendingFlows) UDPMarker() (string, error) {
	_ = flow.packet.SetDeadline(time.Now().Add(time.Second))
	// SOCKS5 UDP header for 127.0.0.28:443 followed by one witness byte.
	if _, err := flow.packet.Write([]byte{0, 0, 0, 1, 127, 0, 0, 28, 1, 187, 'x'}); err != nil {
		return "", err
	}
	var response [32]byte
	n, err := flow.packet.Read(response[:])
	if err != nil {
		return "", err
	}
	if n != 11 || response[3] != 1 {
		return "", io.ErrUnexpectedEOF
	}
	return string(response[10:n]), nil
}
