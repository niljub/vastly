package picker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
)

type Select func(context.Context, *bufio.Reader, []Row, int, time.Duration) (int64, error)

var errCancelled = errors.New("offer selection cancelled")

// New leaves redirected input/output on the original automatic path unless
// explicitly asked for a line-oriented picker.
func New(mode string, input io.Reader, output io.Writer) Select {
	in, iok := input.(*os.File)
	out, ook := output.(*os.File)
	interactive := iok && ook && term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd()))
	if mode == "off" || (mode == "auto" && !interactive) {
		return nil
	}
	return func(ctx context.Context, reader *bufio.Reader, rows []Row, disk int, usable time.Duration) (int64, error) {
		if len(rows) == 0 {
			return 0, errors.New("no offers")
		}
		t := table{rows: rows, summary: fmt.Sprintf("%d GB disk | Total = hourly x (download ETA + %s usable) + model download", disk, usable)}
		t.order('t')
		if _, err := fmt.Fprintf(output, "Estimates for %d GB disk and %s usable inference. ETA approximates startup by model download time.\nTotal = hourly x (ETA + usable time) + model download. Excludes runtime image, uploads and repeated downloads. Actual Vast billing applies.\n", disk, usable); err != nil {
			return 0, err
		}
		if mode == "auto" && ansi(int(out.Fd())) {
			fd := int(in.Fd())
			width, height, _ := term.GetSize(int(out.Fd()))
			if t.fits(width, height) {
				if state, err := term.MakeRaw(fd); err == nil {
					return func() (id int64, err error) {
						defer func() { err = errors.Join(err, term.Restore(fd, state)) }()
						return t.run(ctx, reader, out, width, height)
					}()
				}
			}
		}
		return t.chooseLine(ctx, reader, output)
	}
}

func (t *table) chooseLine(ctx context.Context, in *bufio.Reader, out io.Writer) (int64, error) {
	for {
		if _, err := io.WriteString(out, t.plain()); err != nil {
			return 0, err
		}
		answer := make(chan string, 1)
		go func() {
			line, err := in.ReadString('\n')
			if err != nil {
				line = ""
			}
			answer <- strings.TrimSpace(line)
		}()
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case line := <-answer:
			if len(line) == 1 && strings.Contains("hdet", line) {
				t.order(line[0])
				continue
			}
			for _, r := range t.rows {
				if line == strconv.FormatInt(r.ID, 10) {
					return r.ID, ctx.Err()
				}
			}
			return 0, errCancelled
		}
	}
}

func (t *table) key(k byte) (int64, error) {
	switch k {
	case 'j':
		t.cursor = min(len(t.rows)-1, t.cursor+1)
	case 'k':
		t.cursor = max(0, t.cursor-1)
	case 'h', 'd', 'e', 't':
		t.order(k)
	case '\r', '\n':
		return t.rows[t.cursor].ID, nil
	case 3, 4, 27, 'q':
		return 0, errCancelled
	}
	return 0, nil
}

func readKey(in *bufio.Reader) byte {
	k, err := in.ReadByte()
	if err != nil {
		return 4
	}
	if k == 27 && in.Buffered() >= 2 {
		seq, _ := in.Peek(2)
		if string(seq) == "[A" || string(seq) == "[B" {
			k = 'j'
			if seq[1] == 'A' {
				k = 'k'
			}
			_, _ = in.Discard(2)
		}
	}
	return k
}

func (t *table) run(ctx context.Context, in *bufio.Reader, out *os.File, width, height int) (int64, error) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	defer func() { _, _ = fmt.Fprint(out, "\x1b[?1049l") }()
	if _, err := fmt.Fprint(out, "\x1b[?1049h"); err != nil {
		return 0, err
	}
	keys := make(chan byte, 1)
	// Only one outstanding read. Never consume a byte from the rent prompt.
	for {
		if _, err := io.WriteString(out, t.screen(width, height)); err != nil {
			return 0, err
		}
		go func() { keys <- readKey(in) }()
	wait:
		for {
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-ticker.C:
				w, h, err := term.GetSize(int(out.Fd()))
				if err == nil && (w != width || h != height) {
					width, height = w, h
					if _, err := io.WriteString(out, t.screen(width, height)); err != nil {
						return 0, err
					}
				}
			case k := <-keys:
				id, err := t.key(k)
				if err != nil || id != 0 {
					return id, err
				}
				break wait
			}
		}
	}
}
