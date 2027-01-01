package picker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Exercise real terminal reads, window changes and restoration without a
// provider, external terminal executable or additional module dependency.
func TestPickerPTY(t *testing.T) {
	t.Setenv("TERM", "xterm")
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Skipf("PTY unavailable: %v", err)
	}
	defer master.Close()
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	before, err := term.GetState(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	resize := func(w, h uint16) {
		t.Helper()
		if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: w, Row: h}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := master.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(master)
	until := func(marker string) string {
		t.Helper()
		var b strings.Builder
		for !strings.HasSuffix(b.String(), marker) {
			c, err := reader.ReadByte()
			if err != nil {
				t.Fatalf("waiting for %q: %v, received %q", marker, err, b.String())
			}
			b.WriteByte(c)
		}
		return b.String()
	}
	pick := New("auto", slave, slave)
	start := func() <-chan error {
		resize(130, 24)
		done := make(chan error, 1)
		go func() {
			id, err := pick(ctx, bufio.NewReader(slave), []Row{{ID: 7}, {ID: 8}}, 100, time.Hour)
			if err == nil && id != 8 {
				err = fmt.Errorf("picked %d", id)
			}
			done <- err
		}()
		until("Esc/q cancel")
		return done
	}
	done := start()
	for _, s := range []string{"\x1b", "[", "B"} {
		master.WriteString(s)
		time.Sleep(10 * time.Millisecond)
	}
	until("2/2")
	until("Esc/q cancel")
	master.WriteString("\x1b[C\x1bOA")
	until("1/2")
	until("Esc/q cancel")
	master.WriteString("\x1bOB")
	until("2/2")
	until("Esc/q cancel")
	resize(40, 5)
	until("\x1b[H\x1b[2J")
	frame := until("Esc/q cancel")
	master.WriteString("\r")
	const leave = "\x1b[?1049l"
	frame += strings.TrimSuffix(until(leave), leave)
	// Every line must fit without wrap, and the selected ID must still be
	// on the first visible row after any scrolling.
	lines := strings.Split(frame, "\r\n")
	for _, line := range lines {
		if len(line) >= 40 {
			t.Fatalf("wrap at 40 columns: %q", line)
		}
	}
	visible := lines[max(0, len(lines)-5):]
	if len(lines) > 5 || visible[0] != "Offer 8  (2/2)" {
		t.Fatalf("40x5 display: %q", visible)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	done = start()
	master.WriteString("\x1b")
	if err := <-done; !errors.Is(err, errCancelled) {
		t.Fatalf("Esc: %v", err)
	}
	after, err := term.GetState(int(slave.Fd()))
	if err != nil || *before != *after {
		t.Fatalf("terminal state not restored: %v", err)
	}
}
