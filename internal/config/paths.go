package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

const appDir = "cloudflare-ddns"

// Paths are the files that setup writes and the other commands read by default.
type Paths struct {
	Config string
	Token  string
}

// DefaultPaths returns the files in the user's own configuration folder.
func DefaultPaths() (Paths, error) {
	base, err := baseDir()
	if err != nil {
		return Paths{}, fmt.Errorf("finding the configuration folder: %w", err)
	}

	return Paths{
		Config: filepath.Join(base, appDir, "config.toml"),
		Token:  filepath.Join(base, appDir, "token"),
	}, nil
}

func baseDir() (string, error) {
	if runtime.GOOS != "windows" {
		return os.UserConfigDir()
	}

	// Not AppData\Roaming, which os.UserConfigDir returns: it may be copied to
	// other machines.
	dir := os.Getenv("LOCALAPPDATA")
	if dir == "" {
		return "", errors.New("%LocalAppData% is not set")
	}

	return dir, nil
}

// SaveToken stores the token so that only the current user can read it,
// replacing any earlier one.
func SaveToken(path string, token Token) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	// A new file that is moved into place is never readable by others, not even
	// for a moment, and a failure leaves the earlier token intact. CreateTemp
	// uses mode 0600. On Windows the file inherits the folder's permissions.
	file, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name()) // fails harmlessly once the file was moved

	_, writeErr := file.WriteString(token.Reveal() + "\n")
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}

	return os.Rename(file.Name(), path)
}

// CreateConfig stores a new configuration file. It never replaces one.
func CreateConfig(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	_, writeErr := file.WriteString(text)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		os.Remove(path) // created above, so it is ours
		return err
	}

	return nil
}
