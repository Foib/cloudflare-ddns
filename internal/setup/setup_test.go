package setup

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
)

const id = "0123456789abcdef0123456789abcdef"

var (
	zoneCom = cloudflare.Zone{ID: id, Name: "example.com", Status: "active"}
	zoneOrg = cloudflare.Zone{ID: strings.Repeat("f", 32), Name: "example.org", Status: "pending"}
	denied  = &cloudflare.Error{Status: 403}
)

type fakeDNS struct {
	zones    []cloudflare.Zone
	zonesErr error
	records  map[string][]cloudflare.Record
	listErr  error
}

func (d fakeDNS) Zones(context.Context) ([]cloudflare.Zone, error) { return d.zones, d.zonesErr }

func (d fakeDNS) ListRecords(_ context.Context, _, name string) ([]cloudflare.Record, error) {
	return d.records[name], d.listErr
}

func record(recordType, content string) cloudflare.Record {
	return cloudflare.Record{ID: "r", Type: recordType, Content: content}
}

func TestRun(t *testing.T) {
	one := fakeDNS{
		zones: []cloudflare.Zone{zoneCom},
		records: map[string][]cloudflare.Record{
			"home.example.com":  {record("A", "2.2.2.2"), record("TXT", "x")},
			"alias.example.com": {record("CNAME", "example.net")},
			"many.example.com":  {record("A", "2.2.2.2"), record("A", "3.3.3.3")},
		},
	}

	two := fakeDNS{zones: []cloudflare.Zone{zoneCom, zoneOrg}}
	a, both := []config.Type{config.A}, []config.Type{config.A, config.AAAA}

	tests := map[string]struct {
		dns     map[string]fakeDNS // by token
		secrets []string
		input   string
		env     string
		want    config.Record
		output  string
		wantErr string // if set, nothing may be saved
	}{
		"existing record": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{"good"},
			input:   "home\nn\n\n",
			want:    config.Record{Name: "home.example.com", Types: a},
			output:  "A record: currently 2.2.2.2, WILL BE REPLACED",
		},
		"new record": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{"good"},
			input:   "new\n\ny\n",
			want:    config.Record{Name: "new.example.com", Types: a, Create: true},
			output:  "A record: will be created",
		},
		"one of two types exists": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{"good"},
			input:   "HOME.Example.com.\nyes\ny\n",
			want:    config.Record{Name: "home.example.com", Types: both, Create: true},
			output:  "AAAA record: will be created",
		},
		"zone itself": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{"good"},
			input:   "@\nn\ny\n",
			want:    config.Record{Name: "example.com", Types: a, Create: true},
		},
		"unusable names first": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{"good"},
			input:   "\nhas space\nn\nalias\nn\nmany\nn\nhome\nmaybe\nn\ny\n",
			want:    config.Record{Name: "home.example.com", Types: a},
			output:  "has 2 A records",
		},
		"changed mind about name": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{"good"},
			input:   "home\nn\nn\nnew\nn\ny\n",
			want:    config.Record{Name: "new.example.com", Types: a, Create: true},
		},
		"several zones": {
			dns:     map[string]fakeDNS{"good": two},
			secrets: []string{"good"},
			input:   "y\nx\n0\n3\n2\nhome\nn\ny\n",
			want:    config.Record{Name: "home.example.org", Types: a, ZoneID: zoneOrg.ID, Create: true},
			output:  "can see 2 domains",
		},
		"second token works": {
			dns:     map[string]fakeDNS{"bad": {zonesErr: denied}, "blind": {}, "good": one},
			secrets: []string{"bad", "blind", "good"},
			input:   "home\nn\ny\n",
			want:    config.Record{Name: "home.example.com", Types: a},
			output:  "can't see any domain",
		},
		"padded token": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{" good \r"},
			input:   "home\nn\ny\n",
			want:    config.Record{Name: "home.example.com", Types: a},
		},
		"environment overrides": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{"good"},
			input:   "home\nn\ny\n",
			env:     "other",
			want:    config.Record{Name: "home.example.com", Types: a},
			output:  "CLOUDFLARE_API_TOKEN is set and is used instead",
		},

		"no token works": {
			dns:     map[string]fakeDNS{"bad": {zonesErr: denied}},
			secrets: []string{"bad", "", "two words"},
			wantErr: "no working token",
		},
		"network down": {
			dns:     map[string]fakeDNS{"good": {zonesErr: errors.New("offline")}},
			secrets: []string{"good"},
			wantErr: "offline",
		},
		"records unreadable": {
			dns:     map[string]fakeDNS{"good": {zones: one.zones, listErr: denied}},
			secrets: []string{"good"},
			input:   "home\nn\n",
			wantErr: "403",
		},
		"several zones declined": {
			dns:     map[string]fakeDNS{"good": two},
			secrets: []string{"good"},
			input:   "\n",
			wantErr: "cancelled",
		},
		"input ends early": {
			dns:     map[string]fakeDNS{"good": one},
			secrets: []string{"good"},
			input:   "home\nn\n",
			wantErr: "cancelled",
		},
		"secret not read": {wantErr: "no secret"},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			s, out := newSetup(t, tc.dns, tc.secrets, tc.input)
			s.Getenv = func(key string) string {
				if key == config.TokenEnv {
					return tc.env
				}

				return ""
			}

			err := s.Run(context.Background())
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("got error %v, want it to contain %q", err, tc.wantErr)
				}

				if _, err := os.Stat(filepath.Dir(s.Paths.Config)); !os.IsNotExist(err) {
					t.Error("something was saved")
				}

				return
			}

			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}

			cfg, err := config.Load(s.Paths.Config)
			if err != nil {
				t.Fatal(err)
			}

			if tc.want.ZoneID == "" {
				tc.want.ZoneID = id
			}

			if !reflect.DeepEqual(cfg.Records, []config.Record{tc.want}) {
				t.Errorf("got %+v, want %+v", cfg.Records, tc.want)
			}

			if !strings.Contains(out.String(), tc.output) {
				t.Errorf("output does not contain %q:\n%s", tc.output, out)
			}

			creds, err := config.LoadToken(func(string) string { return "" }, s.Paths.Token)
			if err != nil || creds.Token.Reveal() != "good" {
				t.Errorf("saved token %q, %v", creds.Token.Reveal(), err)
			}

			data, _ := os.ReadFile(s.Paths.Config)
			if strings.Contains(out.String()+string(data), "good") {
				t.Error("the token was printed or is in the configuration")
			}
		})
	}
}

func newSetup(t *testing.T, dns map[string]fakeDNS, secrets []string, input string) (*Setup, *bytes.Buffer) {
	dir := filepath.Join(t.TempDir(), "folder")
	out := &bytes.Buffer{}
	return &Setup{
		In:  bufio.NewReader(strings.NewReader(input)),
		Out: out,
		ReadSecret: func() (string, error) {
			if len(secrets) == 0 {
				return "", errors.New("no secret")
			}

			secret := secrets[0]
			secrets = secrets[1:]
			return secret, nil
		},
		NewDNS: func(token config.Token) DNS { return dns[token.Reveal()] },
		Getenv: func(string) string { return "" },
		Paths:  config.Paths{Config: filepath.Join(dir, "config.toml"), Token: filepath.Join(dir, "token")},
	}, out
}

// TestRunKeepsExistingFiles covers running setup a second time.
func TestRunKeepsExistingFiles(t *testing.T) {
	dns := map[string]fakeDNS{"new": {zones: []cloudflare.Zone{zoneCom}}}
	tests := map[string]struct {
		input     string
		wantToken string
		wantErr   error
	}{
		"replace token": {"y\n", "new\n", nil},
		"keep token":    {"\n", "old\n", ErrCancelled},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			s, _ := newSetup(t, dns, []string{"new"}, tc.input)
			files := map[string]string{s.Paths.Config: "my own # text", s.Paths.Token: "old\n"}
			for path, text := range files {
				if err := config.CreateConfig(path, text); err != nil {
					t.Fatal(err)
				}
			}

			if err := s.Run(context.Background()); !errors.Is(err, tc.wantErr) {
				t.Errorf("got %v, want %v", err, tc.wantErr)
			}

			files[s.Paths.Token] = tc.wantToken
			for path, want := range files {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Errorf("%s contains %q, %v, want %q", filepath.Base(path), got, err, want)
				}
			}
		})
	}
}
