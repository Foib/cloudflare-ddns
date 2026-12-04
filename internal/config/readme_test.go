package config

import (
	"os"
	"strings"
	"testing"
)

func TestReadmeExampleIsValid(t *testing.T) {
	data, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}

	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	_, rest, found := strings.Cut(text, "```toml\n")
	example, _, closed := strings.Cut(rest, "```")
	if !found || !closed {
		t.Fatal("no example found")
	}

	cfg, err := Parse(example)
	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.Records) != 2 {
		t.Errorf("%d records", len(cfg.Records))
	}
}
