package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadToken(t *testing.T) {
	file := func(text string) string {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}

		return path
	}

	none := filepath.Join(t.TempDir(), "none")
	const bom = "\xef\xbb\xbf"

	tests := map[string]struct {
		env, path, saved string
		want, wantErr    string
	}{
		"environment":     {env: "s3cret", want: "s3cret"},
		"padded":          {env: " s3cret\n", want: "s3cret"},
		"file":            {path: file("s3cret\r\n"), want: "s3cret"},
		"file with BOM":   {path: file(bom + "s3cret\n"), want: "s3cret"},
		"saved":           {saved: file("s3cret\n"), want: "s3cret"},
		"env over saved":  {env: "s3cret", saved: file("other"), want: "s3cret"},
		"file over saved": {path: file("s3cret"), saved: file("other"), want: "s3cret"},
		"saved unused":    {env: "s3cret", saved: file(""), want: "s3cret"},
		"none":            {wantErr: "no API token"},
		"none saved":      {saved: none, wantErr: "cloudflare-ddns setup"},
		"both":            {env: "s3cret", path: file("s3cret"), wantErr: "use only one"},
		"blank":           {env: "  ", wantErr: TokenEnv + ": the token is empty"},
		"empty file":      {path: file("\n"), wantErr: TokenFileEnv + ": the token is empty"},
		"empty saved":     {saved: file("\n"), wantErr: "saved token: the token is empty"},
		"missing file":    {path: none, saved: file("other"), wantErr: TokenFileEnv},
		"two lines":       {path: file("s3cret\nother"), wantErr: "spaces or unprintable"},
		"UTF-16 file":     {path: file("\xff\xfes\x003\x00"), wantErr: "spaces or unprintable"},
		"Bearer included": {env: "Bearer s3cret", wantErr: "spaces or unprintable"},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{TokenEnv: tc.env, TokenFileEnv: tc.path}
			creds, err := LoadToken(func(key string) string { return env[key] }, tc.saved)
			if tc.wantErr == "" {
				if err != nil || creds.Token.Reveal() != tc.want {
					t.Fatalf("got %q, %v, want %q", creds.Token.Reveal(), err, tc.want)
				}

				if creds.Source == "" {
					t.Error("no source")
				}

				return
			}

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got error %v, want it to contain %q", err, tc.wantErr)
			}

			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error contains the token: %v", err)
			}
		})
	}
}

func TestTokenIsNotPrinted(t *testing.T) {
	value := "s3cret"
	token := Token{&value}
	nested := struct{ token Token }{token}
	creds := Credentials{Token: token}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		for _, v := range []any{token, &token, nested, &nested, creds, &creds} {
			if out := fmt.Sprintf(format, v); strings.Contains(out, value) {
				t.Errorf("%s of %T prints the token: %s", format, v, out)
			}
		}
	}

	if got := (Token{}).Reveal(); got != "" {
		t.Errorf("zero token reveals %q", got)
	}
}
