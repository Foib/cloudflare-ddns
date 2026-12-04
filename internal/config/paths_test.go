package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDefaultPaths(t *testing.T) {
	base := t.TempDir()
	want := base
	switch runtime.GOOS {
	case "windows":
		t.Setenv("LOCALAPPDATA", base)

	case "darwin":
		t.Setenv("HOME", base)
		want = filepath.Join(base, "Library", "Application Support")

	default:
		t.Setenv("XDG_CONFIG_HOME", base)
	}

	paths, err := DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}

	if paths.Config != filepath.Join(want, appDir, "config.toml") || paths.Token != filepath.Join(want, appDir, "token") {
		t.Errorf("got %+v", paths)
	}
}

func TestDefaultPathsWithoutFolder(t *testing.T) {
	for _, key := range []string{"LOCALAPPDATA", "HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(key, "")
	}

	if paths, err := DefaultPaths(); err == nil {
		t.Errorf("got %+v, want an error", paths)
	}
}

func TestSaveToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	path := filepath.Join(dir, "token")
	none := func(string) string { return "" }
	for _, value := range []string{"first", "second"} {
		if err := SaveToken(path, Token{&value}); err != nil {
			t.Fatal(err)
		}

		creds, err := LoadToken(none, path)
		if err != nil || creds.Token.Reveal() != value || creds.Source != path || creds.Warning != "" {
			t.Errorf("got %q from %q, warning %q, %v", creds.Token.Reveal(), creds.Source, creds.Warning, err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("left-over files: %v, %v", entries, err)
	}

	if runtime.GOOS == "windows" {
		return
	}

	for p, want := range map[string]fs.FileMode{path: 0o600, dir: 0o700} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: mode %v, %v, want %v", p, info.Mode(), err, want)
		}
	}

	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}

	if creds, err := LoadToken(none, path); err != nil || !strings.Contains(creds.Warning, "chmod 600") {
		t.Errorf("warning %q, %v", creds.Warning, err)
	}
}

func TestCreateConfigNeverReplaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "config.toml")
	if err := CreateConfig(path, "first"); err != nil {
		t.Fatal(err)
	}

	if err := CreateConfig(path, "second"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("got %v, want an already-exists error", err)
	}

	if data, err := os.ReadFile(path); err != nil || string(data) != "first" {
		t.Errorf("file contains %q, %v", data, err)
	}
}
