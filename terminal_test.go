package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Foib/cloudflare-ddns/internal/setup"
)

func TestReadMasked(t *testing.T) {
	const gone = "\b \b"
	tests := map[string]struct {
		in, want, shown string
	}{
		"typed":                     {"abc\r", "abc", "***"},
		"newline":                   {"abc\n", "abc", "***"},
		"empty":                     {"\r", "", ""},
		"spaces are kept":           {"a b\r", "a b", "***"},
		"backspace":                 {"abx\x7fc\r", "abc", "***" + gone + "*"},
		"other backspace":           {"abx\x08c\r", "abc", "***" + gone + "*"},
		"backspace at the start":    {"\x7f\x7fa\r", "a", "*"},
		"backspace past the start":  {"a\x7f\x7fb\r", "b", "*" + gone + "*"},
		"clear line":                {"xyz\x15ab\r", "ab", "***" + gone + gone + gone + "**"},
		"arrow keys":                {"a\x1b[D\x1b[1;5Cb\x1bOPc\r", "abc", "***"},
		"delete key":                {"a\x1b[3~b\r", "ab", "**"},
		"bracketed paste":           {"\x1b[200~abc\x1b[201~\r", "abc", "***"},
		"lone escape":               {"\x1babc\r", "abc", "***"},
		"escape then enter":         {"ab\x1b\r", "ab", "**"},
		"broken sequence, enter":    {"ab\x1b[\r", "ab", "**"},
		"other control keys":        {"a\x01\tb\x00c\r", "abc", "***"},
		"Ctrl+D after text":         {"ab\x04c\r", "abc", "***"},
		"multi-byte character":      {"aüb\r", "aüb", "***"},
		"backspace over multi-byte": {"aü\x7fb\r", "ab", "**" + gone + "*"},
		"long paste":                {strings.Repeat("k", 200) + "\r", strings.Repeat("k", 200), strings.Repeat("*", 200)},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var shown bytes.Buffer
			got, err := readMasked(strings.NewReader(tc.in), &shown)
			if err != nil || got != tc.want {
				t.Errorf("got %q, %v, want %q", got, err, tc.want)
			}

			if shown.String() != tc.shown {
				t.Errorf("shown %q, want %q", &shown, tc.shown)
			}
		})
	}
}

func TestReadMaskedCancelled(t *testing.T) {
	for name, in := range map[string]string{"Ctrl+C": "abc\x03def\r", "Ctrl+D": "\x04", "end of input": "abc"} {
		if got, err := readMasked(strings.NewReader(in), io.Discard); got != "" || !errors.Is(err, setup.ErrCancelled) {
			t.Errorf("%s: got %q, %v, want cancellation", name, got, err)
		}
	}

	broken := errors.New("broken")
	if got, err := readMasked(iotest.ErrReader(broken), io.Discard); got != "" || !errors.Is(err, broken) {
		t.Errorf("got %q, %v, want the read error", got, err)
	}
}

func TestReadMaskedLeavesTheRest(t *testing.T) {
	in := strings.NewReader("abc\rnext\r")
	if _, err := readMasked(in, io.Discard); err != nil {
		t.Fatal(err)
	}

	if rest, _ := io.ReadAll(in); string(rest) != "next\r" {
		t.Errorf("left %q", rest)
	}
}
