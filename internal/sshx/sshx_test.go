package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func silentSSH(t *testing.T) (host string, port int, started, closed <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	ready := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		// Read until the client closes. The first SSH identification byte
		// does not prove that the timeout or cancellation worked.
		if _, err := io.ReadFull(conn, make([]byte, 1)); err == nil {
			close(ready)
		}
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
	}()
	t.Cleanup(func() { _ = ln.Close() })
	addr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port, ready, done
}

func TestSilentHandshakeHonorsDeadline(t *testing.T) {
	host, port, _, closed := silentSSH(t)
	start := time.Now()
	_, err := Dial(host, port, "root", nil, 50*time.Millisecond)
	if err == nil {
		t.Fatal("expected handshake timeout")
	}
	if time.Since(start) < 40*time.Millisecond || time.Since(start) > 400*time.Millisecond {
		t.Fatalf("handshake exceeded deadline: %s", time.Since(start))
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("silent peer connection was not closed")
	}
}

func TestSilentHandshakeCancelClosesConn(t *testing.T) {
	host, port, ready, closed := silentSSH(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := DialContext(ctx, host, port, "root", nil, 5*time.Second)
		done <- err
	}()
	defer cancel()
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("SSH handshake did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context cancellation, got %v", err)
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

func sshPeer(t *testing.T, pin string) (*ssh.Client, <-chan ssh.NewChannel, func(), error) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if pin == "" {
		pin = ssh.FingerprintSHA256(signer.PublicKey())
	}
	t.Setenv("VASTLY_SSH_HOST_FINGERPRINT", pin)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	channels := make(chan ssh.NewChannel)
	ctx, disconnect := context.WithCancel(t.Context())
	t.Cleanup(disconnect)
	go func() {
		defer close(channels)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		server, chs, reqs, err := ssh.NewServerConn(conn, config)
		if err != nil {
			return
		}
		defer server.Close()
		go ssh.DiscardRequests(reqs)
		for {
			select {
			case <-ctx.Done():
				return
			case ch, ok := <-chs:
				if !ok {
					return
				}
				select {
				case channels <- ch:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	client, err := WaitSSHContext(context.Background(), "127.0.0.1", ln.Addr().(*net.TCPAddr).Port, "test", nil, time.Now().Add(2*time.Second), nil)
	if client != nil {
		t.Cleanup(func() { _ = client.Close() })
	}
	return client, channels, disconnect, err
}

func TestFingerprintMismatch(t *testing.T) {
	_, _, _, err := sshPeer(t, "SHA256:different")
	if !errors.Is(err, ErrHostKey) {
		t.Fatalf("want fingerprint rejection, got %v", err)
	}
}

func TestCommandOpenAndExecutionAreBounded(t *testing.T) {
	for _, stage := range []string{"silent-open", "cancel-open", "silent-exec", "too-much-output", "normal"} {
		t.Run(stage, func(t *testing.T) {
			client, chans, _, err := sshPeer(t, "")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			start := time.Now()
			done := make(chan error, 1)
			go func() {
				out, err := RunContext(ctx, client, "test", 500*time.Millisecond)
				if err == nil && out != "done" {
					err = errors.New("wrong command output")
				}
				done <- err
			}()
			var open ssh.NewChannel
			select {
			case open = <-chans:
				if open == nil {
					t.Fatal("no session channel")
				}
			case <-time.After(time.Second):
				t.Fatal("no session open")
			}
			switch stage {
			case "cancel-open":
				cancel()
			case "silent-open":
				// Leave the open request pending.
			default:
				ch, reqs, err := open.Accept()
				if err != nil {
					t.Fatal(err)
				}
				defer ch.Close()
				req := <-reqs
				if req == nil {
					t.Fatal("missing exec")
				}
				if stage != "silent-exec" {
					if err := req.Reply(true, nil); err != nil {
						t.Fatal(err)
					}
					data := "done"
					if stage == "too-much-output" {
						data = strings.Repeat("x", maxCommandOutput+1)
					}
					if _, err := io.WriteString(ch, data); err != nil {
						t.Fatal(err)
					}
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					_ = ch.Close()
				}
			}
			select {
			case err := <-done:
				switch stage {
				case "normal":
					if err != nil {
						t.Fatal(err)
					}
				case "too-much-output":
					if err == nil || !strings.Contains(err.Error(), "exceeds") {
						t.Fatalf("want output limit, got %v", err)
					}
				case "cancel-open":
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("want cancellation, got %v", err)
					}
				default:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("want deadline, got %v", err)
					}
				}
			case <-time.After(time.Second):
				t.Fatalf("blocked %v past command budget", time.Since(start))
			}
		})
	}
}

func TestTunnelNoticesLostConnection(t *testing.T) {
	client, _, disconnect, err := sshPeer(t, "")
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := StartTunnel(client, 0, 8000)
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	if !strings.HasPrefix(tunnel.Local, "127.0.0.1:") {
		t.Fatalf("unexpected bind %s", tunnel.Local)
	}
	disconnect()
	select {
	case <-tunnel.Done():
	case <-time.After(time.Second):
		t.Fatal("lost transport not reported")
	}
}

func TestLoadOrCreateReusesPrivateKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "id_ed25519")
	first, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreate(path)
	if err != nil || first.Public != second.Public {
		t.Fatalf("failed to reuse existing key: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal("expected private key permissions")
		}
	}
}
