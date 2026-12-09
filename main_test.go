package main

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

// fakeDNS knows the zone example.com with one record, home.example.com.
type fakeDNS struct{ err error }

func (d fakeDNS) ZoneID(_ context.Context, name string) (string, error) {
	if !strings.HasSuffix(name, ".example.com") {
		return "", errors.New("no zone found")
	}

	return "looked-up", d.err
}

func (d fakeDNS) Zones(context.Context) ([]cloudflare.Zone, error) {
	return []cloudflare.Zone{{ID: configuredZone, Name: "example.com", Status: "active"}}, d.err
}

func (d fakeDNS) ListRecords(_ context.Context, zoneID, name string) ([]cloudflare.Record, error) {
	if zoneID != "looked-up" && zoneID != configuredZone {
		return nil, errors.New("wrong zone " + zoneID)
	}

	if name != "home.example.com" {
		return nil, d.err
	}

	return []cloudflare.Record{{ID: "r1", Type: "A", Name: name, Content: "2.2.2.2", TTL: 1, Proxied: true}}, d.err
}

func (d fakeDNS) CreateRecord(context.Context, string, cloudflare.Record) error {
	return errors.New("writing is not allowed")
}

func (d fakeDNS) UpdateRecord(context.Context, string, cloudflare.Record) error {
	return errors.New("writing is not allowed")
}

const configuredZone = "0123456789abcdef0123456789abcdef"

func TestRun(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}

		return path
	}

	good := write("good.toml", "[[record]]\nname = \"home.example.com\"\n")
	dual := write("dual.toml", "[[record]]\nname = \"home.example.com\"\ntypes = [\"AAAA\", \"A\"]\n")
	onlyIPv6 := write("ipv6.toml", "[[record]]\nname = \"home.example.com\"\ntypes = [\"AAAA\"]\n")
	absent := write("absent.toml", "[[record]]\nname = \"new.example.com\"\n")
	zoneSet := write("zone.toml", "[[record]]\nname = \"home.example.org\"\nzone_id = \""+configuredZone+"\"\n")
	twoZones := write("two.toml", "[[record]]\nname = \"a.example.org\"\n[[record]]\nname = \"home.example.com\"\n")
	bad := write("bad.toml", "[[record]]\nname = \"home\"\n")

	tests := map[string]struct {
		args       []string
		noToken    bool
		noIPv4     bool
		dnsErr     error
		code       int
		stdout     string
		stderr     string
		alsoStderr string
	}{
		"no arguments":      {code: exitUsage, stderr: "Usage:"},
		"help":              {args: []string{"help"}, code: exitOK, stdout: "Usage:"},
		"command help":      {args: []string{"run", "-h"}, code: exitOK, stdout: "Usage:"},
		"unknown command":   {args: []string{"start"}, code: exitUsage, stderr: `unknown command "start"`},
		"unknown flag":      {args: []string{"run", "-x"}, code: exitUsage, stderr: "-x"},
		"extra argument":    {args: []string{"check", "x"}, code: exitUsage, stderr: `unexpected argument "x"`},
		"check has no dry":  {args: []string{"check", "-dry-run"}, code: exitUsage, stderr: "dry-run"},
		"hidden is for gui": {args: []string{"run", "-hidden"}, code: exitUsage, stderr: "-hidden"},
		"version":           {args: []string{"version"}, noToken: true, code: exitOK, stdout: versionString()},
		"version arguments": {args: []string{"version", "x"}, code: exitUsage, stderr: "no arguments"},
		"check valid": {
			args:   []string{"check", "-config", good},
			code:   exitOK,
			stdout: "Record:   home.example.com A (ttl: keep, proxied: keep, if missing: error)",
		},
		"check IPv4 address": {
			args:   []string{"check", "-config", good},
			code:   exitOK,
			stdout: "Public IPv4 address: 1.1.1.1\n",
		},
		"check both addresses": {
			args:   []string{"check", "-config", dual},
			code:   exitOK,
			stdout: "Public IPv4 address: 1.1.1.1\nPublic IPv6 address: 2606:4700::1111\n",
		},
		"check one family fails": {
			args:   []string{"check", "-config", dual},
			noIPv4: true,
			code:   exitFailed,
			stdout: "Public IPv6 address: 2606:4700::1111\n",
			stderr: "no route",
		},
		"check skips unneeded family": {
			args:   []string{"check", "-config", onlyIPv6},
			noIPv4: true,
			code:   exitOK,
			stdout: "Public IPv6",
		},
		"check existing record": {
			args:   []string{"check", "-config", good},
			code:   exitOK,
			stdout: "Cloudflare has home.example.com A 2.2.2.2 (ttl: automatic, proxied: true)\nThe token can read DNS.",
		},
		"check absent record": {
			args:   []string{"check", "-config", absent},
			code:   exitOK,
			stdout: "no records for new.example.com",
		},
		"check configured zone": {
			args:   []string{"check", "-config", zoneSet},
			code:   exitOK,
			stdout: "no records for home.example.org",
		},
		"check one zone missing": {
			args:   []string{"check", "-config", twoZones},
			code:   exitFailed,
			stdout: "home.example.com A 2.2.2.2",
			stderr: "a.example.org: no zone found",
		},
		"check rejected token": {
			args:   []string{"check", "-config", good},
			dnsErr: errors.New("403"),
			code:   exitFailed,
			stdout: "Public IPv4",
			stderr: "home.example.com: 403",
		},
		"check token source": {
			args:   []string{"check", "-config", good},
			code:   exitOK,
			stdout: "Token:    from CLOUDFLARE_API_TOKEN\n",
		},
		"check without folder": {args: []string{"check"}, code: exitUsage, stderr: "no home; use -config"},
		"setup arguments": {
			args:   []string{"setup", "x"},
			code:   exitUsage,
			stderr: "setup takes no arguments",
		},
		"setup not a terminal": {args: []string{"setup"}, code: exitUsage, stderr: "needs a terminal"},
		"check missing file": {
			args:   []string{"check", "-config", filepath.Join(dir, "none")},
			code:   exitUsage,
			stderr: "none",
		},
		"check bad config and no token": {
			args:       []string{"check", "-config", bad},
			noToken:    true,
			code:       exitUsage,
			stderr:     "full name",
			alsoStderr: "no API token",
		},
		"once has no verbose": {args: []string{"once", "-verbose"}, code: exitUsage, stderr: "-verbose"},
		"run bad config": {
			args:   []string{"run", "-verbose", "-dry-run", "-config", bad},
			code:   exitUsage,
			stderr: "full name",
		},
		"once dry run": {
			args:   []string{"once", "-dry-run", "-config", good},
			code:   exitOK,
			stdout: "home.example.com A: would update (2.2.2.2 -> 1.1.1.1, comment: \"\" -> \"cf-ddns synced\")\nDry run, nothing was changed.\n",
		},
		"once failing to write": {
			args:   []string{"once", "-config", good},
			code:   exitFailed,
			stderr: "home.example.com A: updating failed: writing is not allowed\n",
		},
		"once missing record": {
			args:   []string{"once", "-config", absent},
			code:   exitFailed,
			stderr: "new.example.com A: failed: the record doesn't exist",
		},
		"once no address": {
			args:   []string{"once", "-config", good},
			noIPv4: true,
			code:   exitFailed,
			stderr: "no route\nhome.example.com A: skipped: the public address is unknown",
		},
		"once no token": {
			args:    []string{"once", "-config", good},
			noToken: true,
			code:    exitUsage,
			stderr:  "no API token",
		},
		"run no token": {
			args:    []string{"run", "-config", good},
			noToken: true,
			code:    exitUsage,
			stderr:  "no API token",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			getenv := func(key string) string {
				if key == config.TokenEnv && !tc.noToken {
					return "s3cret"
				}

				return ""
			}

			var stdout, stderr bytes.Buffer
			detect := func(_ context.Context, family publicip.Family) (netip.Addr, error) {
				switch {
				case family == publicip.IPv6:
					return netip.MustParseAddr("2606:4700::1111"), nil

				case tc.noIPv4:
					return netip.Addr{}, errors.New("no route")
				}

				return netip.MustParseAddr("1.1.1.1"), nil
			}

			newDNS := func(token config.Token) dnsClient {
				if token.Reveal() != "s3cret" {
					t.Errorf("client got token %q", token.Reveal())
				}

				return fakeDNS{tc.dnsErr}
			}

			a := &app{
				getenv:     getenv,
				stdout:     &stdout,
				stderr:     &stderr,
				detect:     detect,
				newDNS:     newDNS,
				paths:      func() (config.Paths, error) { return config.Paths{}, errors.New("no home") },
				isTerminal: func() bool { return false },
			}

			code := a.run(tc.args)
			if code != tc.code {
				t.Errorf("exit code %d, want %d", code, tc.code)
			}

			if !strings.Contains(stdout.String(), tc.stdout) {
				t.Errorf("stdout %q does not contain %q", &stdout, tc.stdout)
			}

			for _, want := range []string{tc.stderr, tc.alsoStderr} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr %q does not contain %q", &stderr, want)
				}
			}

			if tc.code == exitOK && stderr.Len() > 0 {
				t.Errorf("unexpected stderr %q", &stderr)
			}

			if strings.Contains(stdout.String()+stderr.String(), "s3cret") {
				t.Error("the token was printed")
			}
		})
	}
}

// TestSetupThenCheck runs setup, then check with nothing but what setup saved.
func TestSetupThenCheck(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "folder")
	paths := config.Paths{Config: filepath.Join(dir, "config.toml"), Token: filepath.Join(dir, "token")}
	var stdout, stderr bytes.Buffer
	a := &app{
		getenv:     func(string) string { return "" },
		stdin:      strings.NewReader("home\nn\ny\n"),
		stdout:     &stdout,
		stderr:     &stderr,
		isTerminal: func() bool { return true },
		readSecret: func() (string, error) { return "s3cret", nil },
		paths:      func() (config.Paths, error) { return paths, nil },
		detect: func(context.Context, publicip.Family) (netip.Addr, error) {
			return netip.MustParseAddr("1.1.1.1"), nil
		},
		newDNS: func(token config.Token) dnsClient {
			if token.Reveal() != "s3cret" {
				t.Errorf("client got token %q", token.Reveal())
			}

			return fakeDNS{}
		},
	}

	if code := a.run([]string{"check"}); code != exitUsage || strings.Count(stderr.String(), "cloudflare-ddns setup") != 2 {
		t.Errorf("before setup: exit code %d, stderr %q", code, &stderr)
	}

	stderr.Reset()
	if code := a.run([]string{"setup"}); code != exitOK {
		t.Fatalf("setup: exit code %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}

	stdout.Reset()
	if code := a.run([]string{"check"}); code != exitOK || !strings.Contains(stdout.String(), "Token:    from "+paths.Token) {
		t.Errorf("check: exit code %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}

	if stderr.Len() > 0 {
		t.Errorf("unexpected stderr %q", &stderr)
	}
}
