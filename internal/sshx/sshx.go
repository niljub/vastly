package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

type KeyPair struct {
	PrivatePath string
	Public      string
	Signer      ssh.Signer
}

func LoadOrCreate(path string) (*KeyPair, error) {
	info, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("expected a regular SSH key file")
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		signer, err := ssh.ParsePrivateKey(b)
		if err != nil {
			return nil, fmt.Errorf("parse ssh key: %w", err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, err
		}
		pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		return &KeyPair{PrivatePath: path, Public: pub, Signer: signer}, nil
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "vastly")
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := pem.Encode(file, block); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, err
	}
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	return &KeyPair{PrivatePath: path, Public: pub, Signer: signer}, nil
}

type Tunnel struct {
	client   *ssh.Client
	listener net.Listener
	Local    string
	wg       sync.WaitGroup
	closed   chan struct{}
	shutdown sync.Once
}

// ErrHostKey means a different host answered.
var ErrHostKey = errors.New("SSH host fingerprint mismatch")

// ErrAuth means the host answered and refused this computer's key.
var ErrAuth = errors.New("SSH key rejected")

func hostKeyCallback() ssh.HostKeyCallback {
	expected := strings.TrimSpace(os.Getenv("VASTLY_SSH_HOST_FINGERPRINT"))
	if expected == "" {
		// Ephemeral hosts currently have no provider-supplied fingerprint.
		return ssh.InsecureIgnoreHostKey()
	}
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if ssh.FingerprintSHA256(key) != expected {
			return ErrHostKey
		}
		return nil
	}
}

func Dial(host string, port int, user string, signer ssh.Signer, timeout time.Duration) (*ssh.Client, error) {
	return DialContext(context.Background(), host, port, user, signer, timeout)
}

func DialContext(ctx context.Context, host string, port int, user string, signer ssh.Signer, timeout time.Duration) (*ssh.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if !deadline.After(time.Now()) {
		return nil, fmt.Errorf("ssh timeout")
	}
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	var auth []ssh.AuthMethod
	if signer != nil {
		auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	}
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            auth,
		HostKeyCallback: hostKeyCallback(),
		Timeout:         time.Until(deadline),
	}
	cc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	stop()
	if ctx.Err() != nil {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		// The library has no typed error for this.
		if strings.Contains(err.Error(), "unable to authenticate") {
			err = fmt.Errorf("%w: %w", ErrAuth, err)
		}
		return nil, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return ssh.NewClient(cc, chans, reqs), nil
}

// Definitive reports failures that waiting for the same host cannot fix.
func Definitive(err error) bool {
	var algorithms *ssh.AlgorithmNegotiationError
	return errors.Is(err, ErrHostKey) || errors.As(err, &algorithms)
}

func WaitSSH(host string, port int, user string, signer ssh.Signer, deadline time.Time) (*ssh.Client, error) {
	return WaitSSHContext(context.Background(), host, port, user, signer, deadline, nil)
}

// WaitSSHContext tries again until the host accepts a connection. failed, if
// set, is called after each failed attempt. A wrong host key or an incompatible
// host ends the wait at once. A rejected key does not, because Vast can install
// it a few seconds after SSH starts, but it is reported over later failures.
func WaitSSHContext(ctx context.Context, host string, port int, user string, signer ssh.Signer, deadline time.Time, failed func(error)) (*ssh.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var last error
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		remain := time.Until(deadline)
		if remain > 8*time.Second {
			remain = 8 * time.Second
		}
		c, err := DialContext(ctx, host, port, user, signer, remain)
		if err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if Definitive(err) {
			return nil, err
		}
		if !errors.Is(last, ErrAuth) {
			last = err
		}
		if failed != nil {
			failed(err)
		}
		wait := 3 * time.Second
		if left := time.Until(deadline); left < wait {
			wait = left
		}
		if wait <= 0 {
			break
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	if last == nil {
		last = fmt.Errorf("ssh timeout")
	}
	return nil, last
}

func StartTunnel(client *ssh.Client, localPort, remotePort int) (*Tunnel, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", localPort))
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
	}
	t := &Tunnel{
		client:   client,
		listener: ln,
		Local:    ln.Addr().String(),
		closed:   make(chan struct{}),
	}
	go func() {
		_ = client.Wait()
		t.stop()
	}()
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		for {
			local, err := ln.Accept()
			if err != nil {
				t.stop()
				return
			}
			t.wg.Add(1)
			go func() {
				defer t.wg.Done()
				defer func() { _ = local.Close() }()
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				remote, err := client.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", remotePort))
				cancel()
				if err != nil {
					if errors.Is(err, context.DeadlineExceeded) {
						t.stop()
					}
					return
				}
				defer func() { _ = remote.Close() }()
				go func() { _, _ = io.Copy(remote, local) }()
				_, _ = io.Copy(local, remote)
			}()
		}
	}()
	return t, nil
}

func (t *Tunnel) Client() *ssh.Client {
	if t == nil {
		return nil
	}
	return t.client
}

const maxCommandOutput = 64 << 10

// stdout and stderr are copied by separate goroutines. Keep draining both
// streams after reaching the cap so a noisy remote cannot block completion.
type commandOutput struct {
	mu        sync.Mutex
	buf       strings.Builder
	truncated bool
}

func (b *commandOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(len(p), maxCommandOutput-b.buf.Len())
	_, _ = b.buf.Write(p[:n])
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}

func Run(client *ssh.Client, cmd string, timeout time.Duration) (string, error) {
	return RunContext(context.Background(), client, cmd, timeout)
}

// RunContext includes channel negotiation in the timeout. SSH does not
// support cancelling NewSession, so expiry must close the transport.
func RunContext(ctx context.Context, client *ssh.Client, cmd string, timeout time.Duration) (string, error) {
	if client == nil {
		return "", fmt.Errorf("ssh client is nil")
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()

	session, err := client.NewSession()
	var out commandOutput
	if err == nil {
		session.Stdout, session.Stderr = &out, &out
		err = session.Run(cmd)
		_ = session.Close()
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("SSH command: %w", ctx.Err())
	}
	if err != nil {
		return "", err
	}
	if out.truncated {
		return "", fmt.Errorf("SSH command output exceeds %d bytes", maxCommandOutput)
	}
	return out.buf.String(), nil
}

// Done closes on loss of the underlying SSH transport or listener.
func (t *Tunnel) Done() <-chan struct{} { return t.closed }

func (t *Tunnel) stop() {
	t.shutdown.Do(func() {
		close(t.closed)
		_ = t.listener.Close()
		_ = t.client.Close()
	})
}

func (t *Tunnel) Close() error {
	t.stop()
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

func FreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}
