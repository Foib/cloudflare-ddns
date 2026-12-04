package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

// cloud imitates the Cloudflare API for the zone example.com. It behaves as the
// client assumes; whether Cloudflare does too is for the live test to show.
type cloud struct {
	t       *testing.T
	records []map[string]any
	writes  []string
	lastID  int
}

func (c *cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if got := r.Header.Get("Authorization"); got != "Bearer s3cret" {
		c.t.Errorf("Authorization header is %q", got)
	}

	var body map[string]any
	if r.Method != http.MethodGet {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			c.t.Error(err)
		}

		c.writes = append(c.writes, r.Method)
	}

	const records = "/client/v4/zones/" + configuredZone + "/dns_records"
	var result any
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/client/v4/zones":
		zones := []any{}
		if r.URL.Query().Get("name") == "example.com" {
			zones = append(zones, map[string]any{"id": configuredZone, "name": "example.com", "status": "active"})
		}

		result = zones

	case r.Method == http.MethodGet && r.URL.Path == records:
		found := []any{}
		for _, record := range c.records {
			if record["name"] == r.URL.Query().Get("name.exact") {
				found = append(found, record)
			}
		}

		result = found

	case r.Method == http.MethodPost && r.URL.Path == records:
		c.lastID++
		body["id"] = fmt.Sprintf("new%d", c.lastID)
		c.records = append(c.records, body)
		result = body

	case r.Method == http.MethodPatch:
		for _, record := range c.records {
			if r.URL.Path == records+"/"+record["id"].(string) {
				for key, value := range body {
					record[key] = value
				}

				result = record
			}
		}
	}

	if result == nil {
		c.t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
		return
	}

	json.NewEncoder(w).Encode(map[string]any{
		"success":     true,
		"errors":      []any{},
		"result":      result,
		"result_info": map[string]any{"total_pages": 1},
	})
}

// redirect sends every request to the fake instead.
type redirect struct{ host string }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "api.cloudflare.com" || req.URL.Scheme != "https" {
		return nil, fmt.Errorf("unexpected address %s", req.URL)
	}

	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = "http", r.host
	return new(http.Transport).RoundTrip(req)
}

// TestOnceEndToEnd runs the command with the real client.
func TestOnceEndToEnd(t *testing.T) {
	record := func(id, recordType, name, content string) map[string]any {
		return map[string]any{
			"id":      id,
			"type":    recordType,
			"name":    name,
			"content": content,
			"ttl":     float64(300),
			"proxied": false,
			"comment": "mine",
		}
	}

	c := &cloud{
		t: t,
		records: []map[string]any{
			record("r1", "A", "home.example.com", "2.2.2.2"),
			record("r2", "TXT", "home.example.com", "text"),
			record("r3", "A", "other.example.com", "2.2.2.2"),
			record("r4", "CNAME", "alias.example.com", "example.net"),
		},
	}

	server := httptest.NewServer(c)
	defer server.Close()

	original := http.DefaultTransport
	http.DefaultTransport = redirect{strings.TrimPrefix(server.URL, "http://")}
	defer func() { http.DefaultTransport = original }()

	write := func(text string) string {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}

		return path
	}

	good := write(`
[[record]]
name = "home.example.com"
types = ["A", "AAAA"]
create = true
`)

	mixed := write(`
[[record]]
name = "alias.example.com"
[[record]]
name = "missing.example.com"
[[record]]
name = "home.example.com"
ttl = 60
`)

	address := "1.1.1.1"
	run := func(wantCode int, wantWrites []string, wantOut string, args ...string) (stderr string) {
		t.Helper()
		c.writes = nil
		var stdout, errOut bytes.Buffer
		a := &app{
			getenv: func(key string) string {
				if key == config.TokenEnv {
					return "s3cret"
				}

				return ""
			},
			stdout: &stdout,
			stderr: &errOut,
			paths:  func() (config.Paths, error) { return config.Paths{}, nil },
			detect: func(_ context.Context, family publicip.Family) (netip.Addr, error) {
				if family == publicip.IPv6 {
					return netip.MustParseAddr("2606:4700::1111"), nil
				}

				return netip.MustParseAddr(address), nil
			},
			newDNS: func(token config.Token) dnsClient { return cloudflare.New(token) },
		}

		if code := a.run(append([]string{"once", "-config"}, args...)); code != wantCode {
			t.Errorf("exit code %d, want %d, stderr %q", code, wantCode, &errOut)
		}

		if stdout.String() != wantOut {
			t.Errorf("stdout %q, want %q", &stdout, wantOut)
		}

		if !reflect.DeepEqual(c.writes, wantWrites) {
			t.Errorf("writes %q, want %q", c.writes, wantWrites)
		}

		return errOut.String()
	}

	run(exitOK, nil, "home.example.com A: would update (2.2.2.2 -> 1.1.1.1, comment: \"mine\" -> \"cf-ddns synced\")\n"+
		"home.example.com AAAA: would create (2606:4700::1111, ttl: 60, proxied: false)\n"+
		"Dry run, nothing was changed.\n", good, "-dry-run")

	run(exitOK, []string{"PATCH", "POST"}, "home.example.com A: updated (2.2.2.2 -> 1.1.1.1, comment: \"mine\" -> \"cf-ddns synced\")\n"+
		"home.example.com AAAA: created (2606:4700::1111, ttl: 60, proxied: false)\n", good)

	run(exitOK, nil, "home.example.com A: up to date (1.1.1.1)\n"+
		"home.example.com AAAA: up to date (2606:4700::1111)\n", good)

	address = "9.9.9.9"
	stderr := run(exitFailed, []string{"PATCH"}, "home.example.com A: updated (1.1.1.1 -> 9.9.9.9, ttl: 300 -> 60)\n", mixed)
	for _, want := range []string{
		"alias.example.com A: failed: there is a CNAME",
		"missing.example.com A: failed: the record doesn't exist",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q does not contain %q", stderr, want)
		}
	}

	home := record("r1", "A", "home.example.com", "9.9.9.9")
	home["ttl"] = float64(60)
	home["comment"] = "cf-ddns synced"
	want := []map[string]any{
		home,
		record("r2", "TXT", "home.example.com", "text"),
		record("r3", "A", "other.example.com", "2.2.2.2"),
		record("r4", "CNAME", "alias.example.com", "example.net"),
		{
			"id":      "new1",
			"type":    "AAAA",
			"name":    "home.example.com",
			"content": "2606:4700::1111",
			"ttl":     float64(60),
			"proxied": false,
			"comment": "cf-ddns synced",
		},
	}

	if !reflect.DeepEqual(c.records, want) {
		t.Errorf("records:\n%v\nwant:\n%v", c.records, want)
	}
}

func TestOnceInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr bytes.Buffer
	a := &app{
		stdout: &stdout,
		stderr: &stderr,
		detect: func(context.Context, publicip.Family) (netip.Addr, error) {
			cancel()
			return netip.Addr{}, context.Canceled
		},
		newDNS: func(config.Token) dnsClient { return fakeDNS{} },
	}

	cfg := &config.Config{Records: []config.Record{{Name: "home.example.com", Types: []config.Type{config.A}}}}
	if code := a.once(ctx, cfg, config.Credentials{}, false); code != exitFailed || !strings.Contains(stderr.String(), "Interrupted.") {
		t.Errorf("exit code %d, stderr %q", code, &stderr)
	}
}
