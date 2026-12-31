// Package xraywire adapts BROray's persisted profiles at the core boundary.
// The journal, rollback images and server identity always use the source bytes.
package xraywire

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/BROadmin/broray/internal/strictjson"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
)

var official = map[string]int64{
	// v26.12.31
	"baa3c10832fd2c53b7a0c113c7130c3db373b7b1b9804bef9f82159cd9e76673": 34406524, // Xray-linux-arm64-v8a.zip xray
	"fe0452bc7a5a4d1c9066a8bbb21bca3a2e4f391b39eb16d3e80ca9153888cca4": 35979388, // Xray-linux-arm32-v7a.zip xray
	"360dbcc3e3afe7d80458dba6a56d6158e32cacd7007b1e2b91cf0f17c1430aee": 36110491, // Xray-linux-mips32.zip xray
	"510a21f01e30731d7ce4911148707e28934cc48c2e9afe888e3ecc03207bdc40": 36176027, // Xray-linux-mips32.zip xray_softfloat
	"9c0adb514dc013b60c455238573b67ce9f073573192b97b214bad88c17f496f4": 36110491, // Xray-linux-mips32le.zip xray
	"8da5a34bdf8650602d7fb67c01f7c7e0eeff6b012bb9272fbcf754c4cb229cdf": 36176027, // Xray-linux-mips32le.zip xray_softfloat
	"ef3092f3fd22a027102a4bada7119a5e4741f8eccc3f182be44d30490cb8d956": 36991100, // Xray-linux-64.zip xray

	// v26.12.22
	"edff467a372d6bdbd8a73525cc08cea03979c7c5ff6fb4bfad249b2eef0dc33c": 35848347, // Xray-linux-mips32.zip xray_softfloat
	"1109f5cb80fb8bdeb935e3d0f5ed53a3bad589b2af9550c1a367d0417466995f": 35848347, // Xray-linux-mips32le.zip xray_softfloat

	"097d2bec557a9254e54fb326a1a7214644dfaa1d4bda0d8136fd1ca0c8da2e6a": 35717244, // Xray-linux-arm32-v7a.zip
	"1c5640ac2686869b34620ced0677c46482279bd371fb290dc4bade4a5fec7fcd": 36720764, // Xray-linux-64.zip
	"8c93d7893cbd54510232fa30c3e0a53282b1b531bc949f077976f86ee473bd42": 34144380, // Xray-linux-arm64-v8a.zip
	"a63b83101c98a122617b36baeaeed5b548e4cefb85b741df8f8f2ec8e32ada45": 35848347, // Xray-linux-mips32le.zip
	"3e95adb27fcb38698282d97c64897e8e3913de5f7bff5032017006b7eb1148d5": 35848347, // Xray-linux-mips32.zip
}
var cache struct {
	sync.Mutex
	info   os.FileInfo
	modern bool
}

func same(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime() && a.Sys().(*syscall.Stat_t).Ctim == b.Sys().(*syscall.Stat_t).Ctim
}

// ModernFile hashes an already opened executable without changing its offset.
func ModernFile(f *os.File) bool {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	possible := false
	for _, size := range official {
		if st.Size() == size {
			possible = true
			break
		}
	}
	if !possible {
		return false
	}
	cache.Lock()
	defer cache.Unlock()
	if same(cache.info, st) {
		return cache.modern
	}
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(f, 0, st.Size()))
	after, e := f.Stat()
	if err != nil || e != nil || n != st.Size() || !same(st, after) {
		return false
	}
	cache.info = st
	cache.modern = official[fmt.Sprintf("%x", h.Sum(nil))] == n
	return cache.modern
}
func Modern(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	return ModernFile(f)
}

type object = map[string]any

var incompatible = errors.New("XRAY_CONFIG_INCOMPATIBLE: неоднозначная конфигурация для выбранной версии Xray")

func flatten(dst object, key string) error {
	values, ok := dst[key].([]any)
	if !ok || len(values) != 1 {
		return incompatible
	}
	item, ok := values[0].(object)
	if !ok {
		return incompatible
	}
	for k, v := range item {
		for existing := range dst {
			if strings.EqualFold(existing, k) {
				return incompatible
			}
		}
		dst[k] = v
	}
	delete(dst, key)
	return nil
}
func multiplex(out, settings object, allowed bool) error {
	mux, ok := out["mux"].(object)
	if !ok {
		return incompatible
	}
	delete(out, "mux")
	enabled, ok := mux["enabled"].(bool)
	if !ok && mux["enabled"] != nil {
		return incompatible
	}
	if !enabled {
		return nil
	}
	if !allowed || settings == nil || settings["multiplex"] != nil {
		return incompatible
	}
	m := object{"maxInnerConns": 8, "xudpProxyUDP443": "reject"}
	for k, v := range mux {
		switch k {
		case "enabled":
		case "concurrency":
			if v != json.Number("0") {
				m["maxInnerConns"] = v
			}
		case "xudpConcurrency":
			m["xudpMaxInnerConns"] = v
		case "xudpProxyUDP443":
			m[k] = v
		default:
			return incompatible
		}
	}
	settings["multiplex"] = m
	return nil
}
func Project(raw []byte) ([]byte, error) {
	if len(raw) > 4<<20 {
		return nil, incompatible
	}
	v, err := strictjson.DecodeLocal(raw)
	if err != nil {
		return nil, incompatible
	}
	doc, ok := v.(object)
	if !ok {
		return nil, incompatible
	}
	list, _ := doc["outbounds"].([]any)
	changed := false
	for _, entry := range list {
		out, _ := entry.(object)
		settings, _ := out["settings"].(object)
		proto, _ := out["protocol"].(string)
		proto = strings.ToLower(proto)
		vx := proto == "vless" || proto == "vmess"
		key := "servers"
		switch proto {
		case "vmess", "vless":
			key = "vnext"
		case "shadowsocks", "trojan", "http", "socks":
		default:
			key = ""
		}
		if _, found := settings[key]; found && key != "" {
			if flatten(settings, key) != nil {
				return nil, incompatible
			}
			if _, users := settings["users"]; vx || users {
				if !vx && proto != "http" && proto != "socks" || flatten(settings, "users") != nil {
					return nil, incompatible
				}
			}
			if alt, ok := settings["alterId"]; ok && proto == "vmess" {
				if alt != json.Number("0") {
					return nil, incompatible
				}
				delete(settings, "alterId")
			}
			changed = true
		}
		if _, ok := out["mux"]; ok {
			if err := multiplex(out, settings, vx); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(doc)
}

// Adapt is used only for short-lived checks and isolated probes.
func Adapt(cmd *exec.Cmd, path string) error {
	if !Modern(cmd.Path) {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4<<20 {
		return incompatible
	}
	raw, err := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if err != nil {
		return err
	}
	data, err := Project(raw)
	if err != nil {
		return err
	}
	if !bytes.Equal(data, raw) {
		cmd.Args = append(cmd.Args[:len(cmd.Args)-1], "stdin:", "-format", "json")
		cmd.Stdin = bytes.NewReader(data)
	}
	return nil
}
