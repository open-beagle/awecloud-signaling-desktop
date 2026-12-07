package httpsbridge

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func startTestBridge(t *testing.T, target string) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, target) }()
	return listener.Addr().String(), func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("bridge stopped with error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("bridge did not stop")
		}
	}
}

func TestProbeRequiresLiveTarget(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request := make([]byte, len(RouterProbeRequest))
				if _, err := io.ReadFull(conn, request); err == nil && string(request) == RouterProbeRequest {
					_, _ = io.WriteString(conn, RouterProbeReply)
				}
			}()
		}
	}()
	addr, stop := startTestBridge(t, target.Addr().String())
	defer stop()
	if err := probe(addr); err != nil {
		t.Fatalf("healthy bridge probe: %v", err)
	}
	_ = target.Close()
	if err := probe(addr); err == nil {
		t.Fatal("probe succeeded without Desktop target")
	}
}

func TestBridgePassesOpaqueBytesConcurrently(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()
	addr, stop := startTestBridge(t, target.Addr().String())
	defer stop()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.DialTimeout("tcp", addr, time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			payload := []byte{0x16, 0x03, 0x01, 0x00, 0x05, 0x42, 0x45, 0x41, 0x47, 0x4c, 0x45}
			if _, err := conn.Write(payload); err != nil {
				t.Error(err)
				return
			}
			got := make([]byte, len(payload))
			if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, payload) {
				t.Errorf("opaque payload mismatch: %x, %v", got, err)
			}
		}()
	}
	wg.Wait()
}

func TestBridgeRejectsNonLoopbackListener(t *testing.T) {
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Skipf("wildcard listener unavailable: %v", err)
	}
	defer listener.Close()
	if err := Serve(context.Background(), listener, TargetAddr); err == nil {
		t.Fatal("accepted non-loopback listener")
	}
}

func TestProbeRejectsOtherListener(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			_, _ = io.WriteString(conn, "not our bridge")
		}
	}()
	if err := probe(listener.Addr().String()); err == nil {
		t.Fatal("accepted unrelated 443 service")
	}
}

func TestBridgeShutdownClosesActiveConnection(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	backendAccepted := make(chan net.Conn, 1)
	go func() {
		conn, err := target.Accept()
		if err == nil {
			backendAccepted <- conn
		}
	}()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, target.Addr().String()) }()
	client, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Write([]byte{0x16}); err != nil {
		cancel()
		t.Fatal(err)
	}
	select {
	case backend := <-backendAccepted:
		defer backend.Close()
	case <-time.After(time.Second):
		cancel()
		t.Fatal("bridge never connected to backend")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("bridge did not close active connection on shutdown")
	}
}
