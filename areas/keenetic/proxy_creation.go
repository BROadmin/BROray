package keenetic

import (
	"context"
	"fmt"
	"strconv"
	"time"

	kn "github.com/BROadmin/broray/internal/keenetic"
)

// A global save also commits unrelated pending edits. Compare both views
// outside the one interface we can account for before issuing it.
func withoutProxy(lines []string, name string) ([]string, bool) {
	block, rc := extractBlock(lines, name)
	if rc == blockAbsent {
		return lines, len(lines) > 0
	}
	if rc != blockOK {
		return nil, false
	}
	for i, line := range lines {
		if line == "interface "+name {
			return append(lines[:i:i], lines[i+len(block)+1:]...), true
		}
	}
	return nil, false
}

func (sn snapshots) sameOutside(name string, baseline []string) bool {
	if sn.err != nil {
		return false
	}
	live, ok := withoutProxy(sn.running, name)
	saved, valid := withoutProxy(sn.startup, name)
	return ok && valid && kn.SameConfiguration(live, saved) && (baseline == nil || kn.SameConfiguration(live, baseline))
}

// Only an acknowledged creation in a previously unused slot can authorize
// cleanup. A failed stage may have applied before its reply was lost.
type proxyCreation struct {
	name, host, desc string
	port             int
	before           []string
	attempted        map[string]bool
	confirmed        map[string]bool
	publicDown       bool // exact defaults observed immediately after acknowledged creation
}

func (p *proxyCreation) matches(lines []string) bool {
	block, rc := extractBlock(lines, p.name)
	if rc != blockOK {
		return false
	}
	if p.attempted["admin-up"] && signatureExact(block, p.name, p.host, p.port, p.desc) {
		return p.confirmed["socks5-udp"] == snapshotUDP(lines, p.name)
	}
	// Partial configurations may contain only fields we have sent. Never
	// infer ownership from a name, a description prefix or a failed command.
	seen := map[string]bool{}
	for i, line := range block[1:] {
		var key string
		switch {
		case line == "    proxy protocol socks5":
			key = "protocol"
		case line == socks5UDPLine:
			key = "socks5-udp"
		case line == "    proxy upstream "+p.host+" "+strconv.Itoa(p.port):
			key = "upstream"
		case line == "    down" && p.publicDown && i == len(block)-2:
			key = "admin-down"
		case line == "    security-level public":
			key = "security-level"
		case descriptionMatches(p.desc, line):
			key = "description"
		case line == "    up":
			key = "admin-up"
		default:
			return false
		}
		initial := p.publicDown && (key == "security-level" || key == "admin-down")
		if seen[key] || (!initial && !p.attempted[key]) {
			return false
		}
		seen[key] = true
	}
	// Do not accept a replacement that lost an observed default. A lost
	// reply to up can leave either the original down or the exact up state.
	if p.publicDown && (!seen["security-level"] || !seen["admin-down"] || seen["admin-up"]) {
		return false
	}
	for key := range p.confirmed {
		if !seen[key] {
			return false
		}
	}
	return true
}

func (p *proxyCreation) valid(sn snapshots) bool {
	return sn.sameOutside(p.name, p.before) && p.matches(sn.running) &&
		(nameAbsent(sn.startup, p.name) || (p.attempted["save"] && p.matches(sn.startup)))
}

func (s *service) rollbackCreation(ctx context.Context, p *proxyCreation) bool {
	sn := s.capture(ctx)
	if !sn.sameOutside(p.name, p.before) {
		return false
	}
	if nameAbsent(sn.running, p.name) {
		return p.attempted["protocol"] && nameAbsent(sn.startup, p.name) && !p.attempted["save"]
	}
	if !p.valid(sn) || s.run(ctx, p.name, stageCmd{"delete-interface", "no interface " + p.name}) != nil {
		return false
	}
	sn = s.capture(ctx)
	if !sn.sameOutside(p.name, p.before) || !nameAbsent(sn.running, p.name) {
		return false
	}
	if nameAbsent(sn.startup, p.name) {
		// No persisted change to undo. A rejected or lost acknowledgement
		// is not permission for another global save.
		return !p.attempted["save"]
	}
	if !p.attempted["save"] || !p.matches(sn.startup) {
		return false
	}
	if s.save(ctx, p.name, "rollback-save", func(now snapshots) bool {
		return now.sameOutside(p.name, p.before) && nameAbsent(now.running, p.name) && (nameAbsent(now.startup, p.name) || p.matches(now.startup))
	}) != nil {
		return false
	}
	for i := 0; i < convergenceAttempts; i++ {
		sn = s.capture(ctx)
		if sn.sameOutside(p.name, p.before) && nameAbsent(sn.running, p.name) && nameAbsent(sn.startup, p.name) {
			return true
		}
		if i+1 < convergenceAttempts && sleepCtx(ctx, convergenceDelay) != nil {
			break
		}
	}
	return false
}

func (s *service) createProxy(ctx context.Context, name, host string, port int, desc, mode string) (err error) {
	dc, ok := descriptionCommand(name, desc)
	if !ok || !validName(name) || !validIPv4(host) || !validPort(port) {
		return failLines("BRORAY_PROXY_ERROR:PROXY_COMMAND_NOT_AUTHORIZED")
	}
	sn := s.capture(ctx)
	if !sn.sameOutside(name, nil) || !nameAbsent(sn.running, name) || !nameAbsent(sn.startup, name) {
		return failLines("BRORAY_PROXY_ERROR:PROXY_SAFE_SELECTION_FAILED:занятое имя или несохранённые изменения")
	}
	p := proxyCreation{name: name, host: host, port: port, desc: desc, before: sn.running, attempted: map[string]bool{}, confirmed: map[string]bool{}}
	prefix := "interface " + name
	if err = s.run(ctx, name, stageCmd{"create-interface", prefix}); err != nil {
		// A concurrent creator may have won. Never delete on rejected creation.
		after := s.capture(ctx)
		if after.err != nil || !nameAbsent(after.running, name) || !nameAbsent(after.startup, name) {
			return fmt.Errorf("%v\nBRORAY_PROXY_ERROR:PROXY_RECOVERY_REQUIRED:%s", err, name)
		}
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if !s.rollbackCreation(cleanup, &p) {
			err = fmt.Errorf("%v\nBRORAY_PROXY_ERROR:PROXY_RECOVERY_REQUIRED:%s", err, name)
		}
	}()
	// Poll reads only. Never replay a mutation on timeout.
	for i := 0; ; i++ {
		sn = s.capture(ctx)
		// NC-1812 emits both defaults on an otherwise empty interface.
		// Learn the pair only here, never from a later error or rollback.
		if b, rc := extractBlock(sn.running, name); rc == blockOK && len(b) == 3 &&
			b[1] == "    security-level public" && b[2] == "    down" &&
			sn.sameOutside(name, p.before) && nameAbsent(sn.startup, name) {
			p.publicDown = true
		}
		if p.valid(sn) {
			break
		}
		if i+1 >= convergenceAttempts || sn.err == nil && !nameAbsent(sn.running, name) || sleepCtx(ctx, convergenceDelay) != nil {
			return failLines("BRORAY_PROXY_ERROR:PROXY_CREATE_UNCONFIRMED:" + name)
		}
	}
	send := func(stage, cmd string) error {
		p.attempted[stage] = true
		if err := s.run(ctx, name, stageCmd{stage, cmd}); err != nil {
			return err
		}
		if stage != "connect" && stage != "save" {
			p.confirmed[stage] = true
		}
		return nil
	}
	if err = send("protocol", prefix+" proxy protocol socks5"); err != nil {
		return err
	}
	want := udpOff
	if !s.udpUnsupported(ctx) {
		if !p.valid(s.capture(ctx)) {
			return failLines("BRORAY_PROXY_ERROR:PROXY_CREATE_UNCONFIRMED:protocol")
		}
		if err = send("socks5-udp", prefix+" proxy socks5-udp"); err != nil {
			if !udpUnsupportedErr(err) {
				return err
			}
			delete(p.attempted, "socks5-udp")
			s.recordUDP(ctx, false)
		} else {
			want = udpOn
			s.recordUDP(ctx, true)
		}
	}
	for _, c := range []stageCmd{
		{"upstream", prefix + " proxy upstream " + host + " " + strconv.Itoa(port)},
		{"connect", prefix + " proxy connect"},
		{"description", dc},
		{"security-level", prefix + " security-level public"},
		{"admin-up", prefix + " up"},
	} {
		if !p.valid(s.capture(ctx)) {
			return failLines("BRORAY_PROXY_ERROR:PROXY_CREATE_UNCONFIRMED:" + c.stage)
		}
		if err = send(c.stage, c.cmd); err != nil {
			return err
		}
	}
	if err = sleepCtx(ctx, settleDelay); err != nil {
		return err
	}
	sn = s.capture(ctx)
	if !p.valid(sn) || !sourceExact(sn.running, name, host, port, desc, "") || snapshotUDP(sn.running, name) != (want == udpOn) {
		return failLines("BRORAY_PROXY_ERROR:PROXY_CREATE_UNCONFIRMED:save")
	}
	if err = send("save", "system configuration save"); err != nil {
		return err
	}
	if !s.waitPresent(ctx, name, host, port, desc, want) {
		return failLines("BRORAY_PROXY_ERROR:PROXY_CREATE_CONVERGENCE_TIMEOUT:running/startup/runtime не сошлись после сохранения")
	}
	return s.ownerWrite(ctx, name, mode, host, port, desc)
}
