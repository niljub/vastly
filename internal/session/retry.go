package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/niljub/vastly/internal/launch"
	"github.com/niljub/vastly/internal/sshx"
	"github.com/niljub/vastly/internal/vast"
	"golang.org/x/crypto/ssh"
)

// How long a rental is kept while Vast or the connection does not answer. The
// container watchdog allows about 15 minutes without a heartbeat.
var transientGrace = 120 * time.Second

// retryStep is the first retry delay and the pace of repeated inventories.
func retryStep() time.Duration { return transientGrace / 120 }

// connectionError marks an SSH failure, which says nothing about the lease.
type connectionError struct{ error }

func (e connectionError) Unwrap() error { return e.error }

// transient reports failures that can pass by themselves. A wrong identity, a
// missing instance, a rejected key and a price violation are definitive.
func transient(err error) bool {
	if errors.Is(err, vast.ErrIdentity) || errors.Is(err, vast.ErrNoInstance) || errors.Is(err, sshx.ErrHostKey) {
		return false
	}
	var api *vast.HTTPError
	if errors.As(err, &api) {
		return api.Status == 429 || api.Status >= 500
	}
	var network net.Error
	var connection connectionError
	return errors.As(err, &network) || errors.As(err, &connection) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, vast.ErrInventory)
}

// outage tracks one run of consecutive transient failures.
type outage struct {
	out              io.Writer
	since            time.Time
	tries, malformed int
}

// pause waits before the next attempt. It returns an error when the failure is
// definitive, the grace period is used up or ctx ends.
func (o *outage) pause(ctx context.Context, err error) error {
	// A malformed reply is an answer, not an outage, so it gets fewer attempts.
	if ctx.Err() != nil || !transient(err) || (errors.Is(err, vast.ErrInventory) && o.malformed >= 3) {
		return err
	}
	if errors.Is(err, vast.ErrInventory) {
		o.malformed++
	}
	if o.since.IsZero() {
		o.since = time.Now()
		fmt.Fprintf(o.out, "warning: %v; keeping the lease and retrying for up to %s\n", err, transientGrace)
	}
	left := transientGrace - time.Since(o.since)
	if left <= 0 {
		return fmt.Errorf("no recovery within %s: %w", transientGrace, err)
	}
	delay := min(retryStep()<<min(o.tries, 4), transientGrace/8)
	var api *vast.HTTPError
	if errors.As(err, &api) {
		delay = max(delay, api.RetryAfter)
	}
	o.tries++
	return wait(ctx, min(delay, left))
}

func (o *outage) over() {
	if !o.since.IsZero() {
		fmt.Fprintln(o.out, "connection restored")
	}
	o.since, o.tries, o.malformed = time.Time{}, 0, 0
}

// retry repeats op through one transient outage.
func (rt *Runtime) retry(ctx context.Context, op func() error) error {
	o := outage{out: rt.err()}
	for {
		err := op()
		if err == nil {
			o.over()
			return nil
		}
		if err := o.pause(ctx, err); err != nil {
			return err
		}
	}
}

// link is the SSH tunnel of one session. After a loss it reconnects to the same
// host on the same local port, so the published endpoint stays valid.
type link struct {
	tunnel  *sshx.Tunnel
	connect func(context.Context) (*sshx.Tunnel, error)
}

// checkWatchdog requires a running watchdog. Only a command that ran and failed
// shows that it is missing. Anything else is a connection failure.
func (l *link) checkWatchdog(ctx context.Context) error {
	if err := l.beat(ctx); err != nil {
		return err
	}
	_, err := sshx.RunContext(ctx, l.tunnel.Client(), launch.WatchdogCheck, 5*time.Second)
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return errors.New("the container watchdog is not running, so nothing would stop the rental if this computer failed")
	}
	if err != nil {
		return connectionError{fmt.Errorf("watchdog check failed: %w", err)}
	}
	return nil
}

func (l *link) beat(ctx context.Context) error {
	select {
	case <-l.tunnel.Done():
		_ = l.tunnel.Close()
		tunnel, err := l.connect(ctx)
		if err != nil {
			return connectionError{fmt.Errorf("SSH tunnel lost: %w", err)}
		}
		l.tunnel = tunnel
	default:
	}
	if _, err := sshx.RunContext(ctx, l.tunnel.Client(), "touch /tmp/vastly-heartbeat", 5*time.Second); err != nil {
		return connectionError{fmt.Errorf("heartbeat failed: %w", err)}
	}
	return nil
}
