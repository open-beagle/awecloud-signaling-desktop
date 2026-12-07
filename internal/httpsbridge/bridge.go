package httpsbridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	ListenAddr         = "127.0.0.1:443"
	TargetAddr         = "127.0.0.1:18443"
	probeRequest       = "BEAGLE_SIGNAL_HTTPS_BRIDGE_V1\n"
	probeReply         = "BEAGLE_SIGNAL_HTTPS_BRIDGE_READY_V1\n"
	RouterProbeRequest = "BEAGLE_SIGNAL_SNI_ROUTER_V1\n"
	RouterProbeReply   = "BEAGLE_SIGNAL_SNI_ROUTER_READY_V1\n"
)

// Ready confirms that our bridge, rather than an unrelated service, owns 443
// and that the unprivileged Desktop router is accepting connections.
func Ready() error { return probe(ListenAddr) }

func probe(addr string) error {
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	if _, err := io.WriteString(conn, probeRequest); err != nil {
		return err
	}
	reply := make([]byte, len(probeReply))
	if _, err := io.ReadFull(conn, reply); err != nil {
		return err
	}
	if string(reply) != probeReply {
		return fmt.Errorf("unexpected HTTPS bridge response")
	}
	return nil
}

// Serve forwards opaque TCP bytes between the privileged loopback listener
// and the fixed, unprivileged Desktop SNI router. It never terminates TLS.
func Serve(ctx context.Context, listener net.Listener, target string) error {
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok || addr.IP == nil || !addr.IP.IsLoopback() {
		return errors.New("HTTPS bridge must bind loopback only")
	}
	var wg sync.WaitGroup
	stopListener := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stopListener()
	defer wg.Wait()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			handleConn(ctx, conn, target)
		}()
	}
}

func handleConn(ctx context.Context, client net.Conn, target string) {
	defer client.Close()
	stopClient := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopClient()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	var first [1]byte
	if _, err := io.ReadFull(client, first[:]); err != nil {
		return
	}
	if first[0] == probeRequest[0] {
		rest := make([]byte, len(probeRequest)-1)
		if _, err := io.ReadFull(client, rest); err != nil || string(append(first[:], rest...)) != probeRequest {
			return
		}
		backend, err := net.DialTimeout("tcp", target, time.Second)
		if err != nil {
			return
		}
		defer backend.Close()
		_ = backend.SetDeadline(time.Now().Add(time.Second))
		if _, err := io.WriteString(backend, RouterProbeRequest); err != nil {
			return
		}
		reply := make([]byte, len(RouterProbeReply))
		if _, err := io.ReadFull(backend, reply); err != nil || string(reply) != RouterProbeReply {
			return
		}
		_, _ = io.WriteString(client, probeReply)
		return
	}
	backend, err := net.DialTimeout("tcp", target, 2*time.Second)
	if err != nil {
		return
	}
	defer backend.Close()
	stopBackend := context.AfterFunc(ctx, func() { _ = backend.Close() })
	defer stopBackend()
	_ = client.SetReadDeadline(time.Time{})
	_ = backend.SetDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(backend, io.MultiReader(bytes.NewReader(first[:]), client))
		if tcp, ok := backend.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, backend)
	if tcp, ok := client.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
	wg.Wait()
}
