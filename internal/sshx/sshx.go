package sshx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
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
	if b, err := os.ReadFile(path); err == nil {
		signer, err := ssh.ParsePrivateKey(b)
		if err != nil {
			return nil, fmt.Errorf("parse ssh key: %w", err)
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
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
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
}

func Dial(host string, port int, user string, signer ssh.Signer, timeout time.Duration) (*ssh.Client, error) {
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // ephemeral Vast hosts
		Timeout:         timeout,
	}
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	return ssh.Dial("tcp", addr, cfg)
}

func WaitSSH(host string, port int, user string, signer ssh.Signer, deadline time.Time) (*ssh.Client, error) {
	var last error
	for time.Now().Before(deadline) {
		c, err := Dial(host, port, user, signer, 8*time.Second)
		if err == nil {
			return c, nil
		}
		last = err
		time.Sleep(3 * time.Second)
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
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		for {
			local, err := ln.Accept()
			if err != nil {
				select {
				case <-t.closed:
					return
				default:
					return
				}
			}
			t.wg.Add(1)
			go func() {
				defer t.wg.Done()
				defer func() { _ = local.Close() }()
				remote, err := client.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", remotePort))
				if err != nil {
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

func Run(client *ssh.Client, cmd string, timeout time.Duration) (string, error) {
	if client == nil {
		return "", fmt.Errorf("ssh client is nil")
	}
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer func() { _ = session.Close() }()
	done := make(chan struct{})
	var out []byte
	var runErr error
	go func() {
		out, runErr = session.CombinedOutput(cmd)
		close(done)
	}()
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	select {
	case <-done:
		return string(out), runErr
	case <-time.After(timeout):
		_ = session.Close()
		return "", fmt.Errorf("ssh command timeout")
	}
}

func (t *Tunnel) Close() error {
	select {
	case <-t.closed:
	default:
		close(t.closed)
	}
	if t.listener != nil {
		_ = t.listener.Close()
	}
	if t.client != nil {
		_ = t.client.Close()
	}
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
