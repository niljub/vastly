package vast

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/vasttest"
)

// After a network switch the old connection stays open but nothing arrives.
// Once a request on it has timed out, the next one must use a new connection.
func TestDeadConnectionIsNotReused(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Errorf("request used %s", r.Proto)
		}
		_, _ = io.WriteString(w, vasttest.EmptyInventory)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	// The relay swallows all traffic of connections opened before the switch.
	var network atomic.Int32
	relay, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = relay.Close() }()
	go func() {
		for {
			client, err := relay.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				_ = client.Close()
				return
			}
			opened := network.Load()
			pass := func(dst, src net.Conn) {
				defer func() { _ = dst.Close() }()
				buf := make([]byte, 32<<10)
				for {
					n, err := src.Read(buf)
					if err != nil {
						return
					}
					if network.Load() == opened {
						_, _ = dst.Write(buf[:n])
					}
				}
			}
			go pass(server, client)
			go pass(client, server)
		}
	}()

	c := New(strings.Replace(srv.URL, srv.Listener.Addr().String(), relay.Addr().String(), 1), "fixture-key")
	transport, ok := c.HTTPClient.Transport.(*http.Transport)
	if !ok {
		transport = http.DefaultTransport.(*http.Transport).Clone()
		c.HTTPClient.Transport = transport
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	// Trust the test server, but keep every other TLS setting of the client.
	// Replacing them would hide a protocol that the client wrongly offers.
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.RootCAs = roots
	c.HTTPClient.Timeout = 500 * time.Millisecond
	defer transport.CloseIdleConnections()

	if _, err := c.ListInstances(); err != nil {
		t.Fatal(err)
	}
	network.Add(1)
	if _, err := c.ListInstances(); err == nil {
		t.Fatal("the dead connection answered")
	}
	if _, err := c.ListInstances(); err != nil {
		t.Fatalf("no recovery on the new network: %v", err)
	}
}
