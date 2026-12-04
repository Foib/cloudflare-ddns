package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"strings"
)

const (
	TokenEnv     = "CLOUDFLARE_API_TOKEN"
	TokenFileEnv = "CLOUDFLARE_API_TOKEN_FILE"
)

// Token is an API token. It never prints its value, so that it can't end up in
// logs or error messages by accident; use Reveal to get it. The value is behind a
// pointer because fmt ignores String methods on unexported struct fields and would
// otherwise print a Token nested in one.
type Token struct{ value *string }

func (Token) String() string   { return "[redacted]" }
func (Token) GoString() string { return "[redacted]" }

// Reveal returns the actual token.
func (t Token) Reveal() string {
	if t.value == nil {
		return ""
	}

	return *t.value
}

// ParseToken checks that text can be a token. Errors never contain it.
func ParseToken(text string) (Token, error) {
	value := strings.TrimSpace(text)
	if value == "" {
		return Token{}, errors.New("the token is empty")
	}

	for _, r := range value {
		// Anything else can't be sent in an HTTP header.
		if r <= ' ' || r > '~' {
			return Token{}, errors.New("the token contains spaces or unprintable characters")
		}
	}

	return Token{&value}, nil
}

// Credentials are a token and where it came from.
type Credentials struct {
	Token   Token
	Source  string
	Warning string // empty if there is nothing to warn about
}

// LoadToken reads the API token from the environment, from the file the
// environment points to, or from the file saved by setup, in this order.
// Errors never contain the token.
func LoadToken(getenv func(string) string, savedPath string) (Credentials, error) {
	value, path := getenv(TokenEnv), getenv(TokenFileEnv)

	switch {
	case value != "" && path != "":
		return Credentials{}, fmt.Errorf("both %s and %s are set, use only one", TokenEnv, TokenFileEnv)

	case value != "":
		token, err := ParseToken(value)
		if err != nil {
			return Credentials{}, fmt.Errorf("%s: %w", TokenEnv, err)
		}

		return Credentials{Token: token, Source: TokenEnv}, nil

	case path != "":
		token, err := readToken(path)
		if err != nil {
			return Credentials{}, fmt.Errorf("%s: %w", TokenFileEnv, err)
		}

		// Others may be meant to read this one, as with Docker secrets.
		return Credentials{Token: token, Source: path}, nil
	}

	missing := fmt.Errorf("no API token: run \"cloudflare-ddns setup\", or set %s or %s", TokenEnv, TokenFileEnv)
	if savedPath == "" {
		return Credentials{}, missing
	}

	token, err := readToken(savedPath)
	if errors.Is(err, fs.ErrNotExist) {
		return Credentials{}, missing
	}

	if err != nil {
		return Credentials{}, fmt.Errorf("saved token: %w", err)
	}

	return Credentials{Token: token, Source: savedPath, Warning: exposure(savedPath)}, nil
}

func readToken(path string) (Token, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Token{}, err
	}

	// Windows editors may put a byte order mark at the start.
	const bom = "\xef\xbb\xbf"
	return ParseToken(strings.TrimPrefix(string(data), bom))
}

// exposure describes whether other users may read the file. Windows doesn't
// express that in the file mode.
func exposure(path string) string {
	if runtime.GOOS == "windows" {
		return ""
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&0o077 == 0 {
		return ""
	}

	return fmt.Sprintf("other users may be able to read the API token, run: chmod 600 %q", path)
}
