package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/Foib/cloudflare-ddns/internal/setup"
)

func isTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

// readSecret reads a line from the terminal, showing "*" for every character.
func readSecret() (string, error) {
	fd := int(os.Stdin.Fd())

	// In raw mode the terminal passes every key on and shows nothing itself.
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", fmt.Errorf("reading the token: %w", err)
	}
	defer term.Restore(fd, state)

	// A terminal left in raw mode would be unusable after the program ends.
	// Ctrl+C is an ordinary key in raw mode, but a signal can still be sent.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	done := make(chan struct{})
	defer close(done)

	go func() {
		select {
		case <-signals:
			term.Restore(fd, state)
			os.Exit(exitFailed)

		case <-done:
		}
	}()

	return readMasked(os.Stdin, os.Stdout)
}

// Keys as sent by a terminal in raw mode.
const (
	keyCtrlC     = 0x03
	keyCtrlD     = 0x04
	keyBackspace = 0x08
	keyCtrlU     = 0x15
	keyEscape    = 0x1b
	keyDelete    = 0x7f // what most terminals send for backspace
)

// readMasked reads keys up to Enter and writes "*" for every character.
func readMasked(in io.Reader, out io.Writer) (string, error) {
	var line []byte

	// Arrow and function keys are sent as an escape sequence, which is skipped.
	// escape holds what was received of it: nothing, ESC, or ESC and a bracket.
	var escape byte

	// Reading single bytes leaves whatever follows Enter to the next question.
	key := make([]byte, 1)
	for {
		if n, err := in.Read(key); n == 0 {
			if err == nil {
				continue
			}

			if errors.Is(err, io.EOF) {
				err = setup.ErrCancelled
			}

			return "", err
		}

		b := key[0]

		switch {
		case b < ' ': // not part of any sequence, so Enter and Ctrl+C always work

		case escape == '[':
			if b >= 0x40 && b <= 0x7e { // the end of the sequence
				escape = 0
			}

			continue

		case escape == 'O':
			escape = 0
			continue

		case escape == keyEscape && (b == '[' || b == 'O'):
			escape = b
			continue
		}

		escape = 0

		switch {
		case b == '\r' || b == '\n':
			return string(line), nil

		case b == keyCtrlC, b == keyCtrlD && len(line) == 0:
			return "", setup.ErrCancelled

		case b == keyEscape:
			escape = keyEscape

		case b == keyBackspace || b == keyDelete:
			if len(line) > 0 {
				_, size := utf8.DecodeLastRune(line)
				line = line[:len(line)-size]
				erase(out, 1)
			}

		case b == keyCtrlU:
			erase(out, utf8.RuneCount(line))
			line = nil

		case b < ' ': // other control keys

		default:
			line = append(line, b)

			// The other bytes of a multi-byte character add no "*".
			if utf8.RuneStart(b) {
				fmt.Fprint(out, "*")
			}
		}
	}
}

// erase removes the last n characters from the screen.
func erase(out io.Writer, n int) {
	fmt.Fprint(out, strings.Repeat("\b \b", n))
}
