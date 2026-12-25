package sshx

import (
	"context"
	"net"
	"testing"
	"time"
)

func silentSSH(t *testing.T) (host string, port int, closed <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		_ = conn.Close()
	}()
	t.Cleanup(func() { _ = ln.Close() })
	addr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port, done
}

func TestSilentHandshakeHonorsDeadline(t *testing.T) {
	host, port, closed := silentSSH(t)
	start := time.Now()
	_, err := Dial(host, port, "root", nil, 50*time.Millisecond)
	if err == nil {
		t.Fatal("expected handshake timeout")
	}
	if time.Since(start) > 400*time.Millisecond {
		t.Fatalf("handshake exceeded deadline: %s", time.Since(start))
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("silent peer connection was not closed")
	}
}

func TestSilentHandshakeCancelClosesConn(t *testing.T) {
	host, port, closed := silentSSH(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := DialContext(ctx, host, port, "root", nil, 5*time.Second)
		done <- err
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancel error")
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not unblock handshake")
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("cancel did not close the connection")
	}
}
