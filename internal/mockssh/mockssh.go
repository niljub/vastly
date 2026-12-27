// Package mockssh is a loopback SSH host for tests. It runs no commands. It
// forwards every tunnel to one local address, whichever port was requested.
package mockssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"sync"

	"golang.org/x/crypto/ssh"
)

// Host accepts any client. Exec returns the exit status of each command, and
// a negative status leaves the command unanswered.
type Host struct {
	Port        int
	Fingerprint string
	target      string
	exec        func(command string) int
	listener    net.Listener
	mu          sync.Mutex
	conns       []net.Conn
}

func Start(target string, exec func(string) int) (*Host, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	h := &Host{Port: ln.Addr().(*net.TCPAddr).Port, Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), target: target, exec: exec, listener: ln}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			h.mu.Lock()
			h.conns = append(h.conns, conn)
			h.mu.Unlock()
			go h.serve(conn, config)
		}
	}()
	return h, nil
}

// Close drops every connection for good, as a lost host would.
func (h *Host) Close() {
	_ = h.listener.Close()
	h.Drop()
}

// Drop ends the current connections. New ones are still accepted.
func (h *Host) Drop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, conn := range h.conns {
		_ = conn.Close()
	}
	h.conns = nil
}

func (h *Host) serve(conn net.Conn, config *ssh.ServerConfig) {
	defer func() { _ = conn.Close() }()
	_, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	for open := range channels {
		switch open.ChannelType() {
		case "direct-tcpip":
			go h.forward(open)
		case "session":
			go h.session(open)
		default:
			_ = open.Reject(ssh.UnknownChannelType, "unsupported")
		}
	}
}

func (h *Host) forward(open ssh.NewChannel) {
	backend, err := net.Dial("tcp", h.target)
	if err != nil {
		_ = open.Reject(ssh.ConnectionFailed, "no backend")
		return
	}
	defer func() { _ = backend.Close() }()
	channel, requests, err := open.Accept()
	if err != nil {
		return
	}
	defer func() { _ = channel.Close() }()
	go ssh.DiscardRequests(requests)
	go func() {
		_, _ = io.Copy(backend, channel)
		_ = backend.Close()
	}()
	_, _ = io.Copy(channel, backend)
}

func (h *Host) session(open ssh.NewChannel) {
	channel, requests, err := open.Accept()
	if err != nil {
		return
	}
	defer func() { _ = channel.Close() }()
	for request := range requests {
		var command struct{ Text string }
		if request.Type != "exec" || ssh.Unmarshal(request.Payload, &command) != nil {
			_ = request.Reply(false, nil)
			continue
		}
		status := h.exec(command.Text)
		if status < 0 {
			continue
		}
		_ = request.Reply(true, nil)
		_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(status)}))
		return
	}
}
