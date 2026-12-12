//go:build darwin

// Package dnshelper implements the narrowly scoped macOS resolver service.
// It never accepts a filesystem path or arbitrary shell command from Desktop.
package dnshelper

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	SocketPath  = "/var/run/com.open-beagle.signal-dns-helper.sock"
	resolverDir = "/etc/resolver"
	content     = "# Added by Signal Desktop\nnameserver 127.0.0.1\nport 15353\n"
)

var allowedNames = map[string]bool{
	"beagle": true, "verdantflare": true,
	"studio.dev.verdantflare.ai": true,
}

var resolverMu sync.Mutex

type Request struct {
	Action string   `json:"action"`
	Names  []string `json:"names,omitempty"`
}

type response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func Send(req Request) error {
	if err := validateRequest(req); err != nil {
		return err
	}
	conn, err := net.DialTimeout("unix", SocketPath, 2*time.Second)
	if err != nil {
		return fmt.Errorf("DNS 辅助服务未运行，请安装新版完整 PKG: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return err
	}
	var reply response
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&reply); err != nil {
		return err
	}
	if !reply.OK {
		return fmt.Errorf("DNS 辅助服务拒绝操作: %s", reply.Error)
	}
	return nil
}

func validateRequest(req Request) error {
	if req.Action != "sync" && req.Action != "clear" {
		return errors.New("unsupported DNS helper action")
	}
	if req.Action == "clear" {
		if len(req.Names) != 0 {
			return errors.New("clear does not accept names")
		}
		return nil
	}
	if len(req.Names) == 0 || len(req.Names) > len(allowedNames) {
		return errors.New("invalid resolver name count")
	}
	seen := make(map[string]bool, len(req.Names))
	for _, name := range req.Names {
		if !allowedNames[name] || seen[name] {
			return errors.New("unapproved resolver name")
		}
		seen[name] = true
	}
	return nil
}

// Serve runs only from the root-owned launch daemon installed by the PKG.
func Serve() error {
	if os.Geteuid() != 0 {
		return errors.New("DNS helper must run as root")
	}
	if err := removeStaleSocket(); err != nil {
		return err
	}
	listener, err := net.Listen("unix", SocketPath)
	if err != nil {
		return err
	}
	defer listener.Close()
	defer os.Remove(SocketPath)
	if err := os.Chmod(SocketPath, 0666); err != nil {
		return err
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go handle(conn)
	}
}

func removeStaleSocket() error {
	info, err := os.Lstat(SocketPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode()&os.ModeSocket == 0 || st.Uid != 0 {
		return errors.New("unsafe existing DNS helper socket")
	}
	return os.Remove(SocketPath)
}

func handle(raw net.Conn) {
	defer raw.Close()
	conn, ok := raw.(*net.UnixConn)
	if !ok {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	reply := response{}
	defer func() { _ = json.NewEncoder(conn).Encode(reply) }()
	if err := verifyPeer(conn); err != nil {
		reply.Error = err.Error()
		return
	}
	dec := json.NewDecoder(io.LimitReader(conn, 4096))
	dec.DisallowUnknownFields()
	var req Request
	if err := dec.Decode(&req); err != nil {
		reply.Error = "invalid request"
		return
	}
	if err := validateRequest(req); err != nil {
		reply.Error = err.Error()
		return
	}
	resolverMu.Lock()
	err := applyRequest(resolverDir, 0, req)
	resolverMu.Unlock()
	if err != nil {
		reply.Error = err.Error()
		return
	}
	reply.OK = true
}

func verifyPeer(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Xucred
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		cred, socketErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return err
	}
	if socketErr != nil || cred == nil {
		return errors.New("cannot verify DNS helper peer")
	}
	console, err := os.Stat("/dev/console")
	if err != nil {
		return err
	}
	st, ok := console.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 || cred.Uid != st.Uid {
		return errors.New("DNS helper accepts only the active console user")
	}
	return nil
}

func applyRequest(dir string, owner uint32, req Request) error {
	if err := validateRequest(req); err != nil {
		return err
	}
	if err := secureDir(dir, owner, req.Action == "sync"); err != nil {
		return err
	}
	if req.Action == "clear" {
		for name := range allowedNames {
			if _, err := managedFile(filepath.Join(dir, name), owner); err != nil {
				return err
			}
		}
		for name := range allowedNames {
			path := filepath.Join(dir, name)
			if exists, _ := managedFile(path, owner); exists {
				if err := os.Remove(path); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, name := range req.Names {
		if _, err := managedFile(filepath.Join(dir, name), owner); err != nil {
			return err
		}
	}
	for _, name := range req.Names {
		path := filepath.Join(dir, name)
		if data, err := os.ReadFile(path); err == nil && string(data) == content {
			continue
		}
		tmp, err := os.CreateTemp(dir, ".signal-resolver-*")
		if err != nil {
			return err
		}
		tmpPath := tmp.Name()
		if _, err = tmp.WriteString(content); err == nil {
			err = tmp.Chmod(0644)
		}
		if closeErr := tmp.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmpPath, path)
		}
		_ = os.Remove(tmpPath)
		if err != nil {
			return err
		}
	}
	return nil
}

func secureDir(dir string, owner uint32, create bool) error {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) && !create {
		return nil
	}
	if os.IsNotExist(err) {
		if err := os.Mkdir(dir, 0755); err != nil {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || st.Uid != owner || info.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe resolver directory")
	}
	return nil
}

func managedFile(path string, owner uint32) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || st.Uid != owner || info.Mode().Perm()&0022 != 0 {
		return false, fmt.Errorf("unsafe resolver file: %s", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if !strings.HasPrefix(string(data), "# Added by Signal Desktop\n") {
		return false, fmt.Errorf("foreign resolver file: %s", filepath.Base(path))
	}
	return true, nil
}
