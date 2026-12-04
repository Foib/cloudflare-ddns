package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/ddns"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

// network passes requests on without real connections, or fails them all. Real
// connections don't work with synctest's clock.
type network struct {
	// mu guards down and everything handler touches, which the test changes
	// while the daemon runs in another goroutine.
	mu      sync.Mutex
	handler http.Handler
	down    bool
}

func (n *network) RoundTrip(req *http.Request) (*http.Response, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.down {
		return nil, errors.New("network is down")
	}

	recorder := httptest.NewRecorder()
	n.handler.ServeHTTP(recorder, req)
	return recorder.Result(), nil
}

// lockedWriter writes to w while holding mu.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// TestDaemon runs the daemon for hours, on a fake clock, with the real client.
func TestDaemon(t *testing.T) {
	c := &cloud{
		t: t,
		records: []map[string]any{{
			"id":      "r1",
			"type":    "A",
			"name":    "home.example.com",
			"content": "2.2.2.2",
			"ttl":     float64(60),
			"proxied": false,
			"comment": "mine",
		}},
	}

	net := &network{handler: c, down: true}
	original := http.DefaultTransport
	http.DefaultTransport = net
	defer func() { http.DefaultTransport = original }()

	synctest.Test(t, func(t *testing.T) {
		// The daemon runs in its own goroutine. net.mu guards everything it
		// shares with the test: the network, the records, the address and the log.
		locked := func(change func()) {
			net.mu.Lock()
			defer net.mu.Unlock()
			change()
		}

		address, detectable := "1.1.1.1", false
		var stdout, stderr bytes.Buffer
		a := &app{
			stdout: &stdout,
			stderr: lockedWriter{&net.mu, &stderr},
			detect: func(context.Context, publicip.Family) (netip.Addr, error) {
				net.mu.Lock()
				defer net.mu.Unlock()

				if !detectable {
					return netip.Addr{}, errors.New("first cause\nsecond cause")
				}

				return netip.MustParseAddr(address), nil
			},
			newDNS: func(token config.Token) dnsClient { return cloudflare.New(token) },
		}

		token, err := config.ParseToken("s3cret")
		if err != nil {
			t.Fatal(err)
		}

		cfg := &config.Config{
			Interval: 5 * time.Minute,
			Records:  []config.Record{{Name: "home.example.com", Types: []config.Type{config.A}}},
		}

		ctx, cancel := context.WithCancel(t.Context())
		code := make(chan int, 1)
		go func() { code <- a.daemon(ctx, cfg, config.Credentials{Token: token}, options{}) }()

		// after lets time pass and checks the record, the number of writes and
		// parts of the log since the last call.
		after := func(d time.Duration, content string, writes int, logged ...string) {
			t.Helper()
			time.Sleep(d)
			synctest.Wait()
			net.mu.Lock()
			defer net.mu.Unlock()

			if got := c.records[0]["content"]; got != content {
				t.Errorf("record is %v, want %s", got, content)
			}

			if len(c.writes) != writes {
				t.Errorf("%d writes, want %d", len(c.writes), writes)
			}

			log := stderr.String()
			for _, want := range logged {
				if !strings.Contains(log, want) {
					t.Errorf("log does not contain %q:\n%s", want, log)
				}
			}

			if len(logged) == 0 && log != "" {
				t.Errorf("unexpected log:\n%s", log)
			}

			if strings.Contains(log, "s3cret") {
				t.Error("the token was logged")
			}

			c.writes = nil
			stderr.Reset()
		}

		// Started before the network is ready, as after a reboot.
		after(0, "2.2.2.2", 0, "started", "first cause; second cause", "level=WARN msg=skipped name=home.example.com type=A")
		locked(func() { detectable = true })
		after(40*time.Second, "2.2.2.2", 0, "network is down") // includes the retries of the client
		locked(func() { net.down = false })
		after(time.Minute+10*time.Second, "1.1.1.1", 1, `level=INFO msg=updated name=home.example.com type=A change="2.2.2.2 -> 1.1.1.1, comment: \"mine\" -> \"cf-ddns synced\""`)

		// Nothing to do, and nothing logged.
		after(time.Hour, "1.1.1.1", 0)

		// Someone edits the record.
		locked(func() { c.records[0]["content"] = "3.3.3.3" })
		after(5*time.Minute, "1.1.1.1", 1, `change="3.3.3.3 -> 1.1.1.1"`)

		// The address changes.
		locked(func() { address = "9.9.9.9" })
		after(5*time.Minute, "9.9.9.9", 1, `change="1.1.1.1 -> 9.9.9.9"`)

		// A long outage, with a new address at the end.
		locked(func() { net.down, detectable = true, false })
		after(3*time.Hour, "9.9.9.9", 0, "detecting the public address failed")
		locked(func() { net.down, detectable, address = false, true, "8.8.8.8" })
		after(5*time.Minute, "8.8.8.8", 1, `change="9.9.9.9 -> 8.8.8.8"`)

		// Cloudflare is unreachable although detection works.
		locked(func() { net.down, address = true, "7.7.7.7" })
		after(time.Hour, "8.8.8.8", 0, "network is down")
		locked(func() { net.down = false })
		after(6*time.Minute, "7.7.7.7", 1, `change="8.8.8.8 -> 7.7.7.7"`)

		locked(func() {
			if c.records[0]["comment"] != "cf-ddns synced" || len(c.records) != 1 {
				t.Errorf("records: %v", c.records)
			}
		})

		cancel()
		if got := <-code; got != exitOK {
			t.Errorf("exit code %d", got)
		}

		after(0, "7.7.7.7", 0, "stopped")
		if stdout.Len() > 0 {
			t.Errorf("unexpected stdout %q", &stdout)
		}
	})
}

func TestLogger(t *testing.T) {
	change := func(action ddns.Action) ddns.Change {
		return ddns.Change{
			Name:   "a",
			Type:   config.A,
			Action: action,
			Before: cloudflare.Record{Content: "2.2.2.2", TTL: 300},
			After:  cloudflare.Record{Content: "1.1.1.1", TTL: config.TTLAuto, Proxied: true},
		}
	}

	failure := errors.New("broken")
	tests := map[string]struct {
		change          ddns.Change
		err             error
		dryRun, verbose bool
		want            string // without the time; empty means nothing
	}{
		"keep":              {change(ddns.Keep), nil, false, false, ""},
		"keep, verbose":     {change(ddns.Keep), nil, false, true, `level=DEBUG msg="up to date" name=a type=A address=2.2.2.2`},
		"create":            {change(ddns.Create), nil, false, false, `level=INFO msg=created name=a type=A address=1.1.1.1`},
		"create, dry run":   {change(ddns.Create), nil, true, false, `level=INFO msg="would create" name=a type=A address=1.1.1.1`},
		"update":            {change(ddns.Update), nil, false, false, `level=INFO msg=updated name=a type=A change="2.2.2.2 -> 1.1.1.1, ttl: 300 -> automatic, proxied: false -> true"`},
		"update, dry run":   {change(ddns.Update), nil, true, false, `level=INFO msg="would update" name=a type=A change="2.2.2.2 -> 1.1.1.1, ttl: 300 -> automatic, proxied: false -> true"`},
		"skip":              {change(ddns.Skip), failure, false, false, `level=WARN msg=skipped name=a type=A error=broken`},
		"fail":              {change(ddns.Fail), failure, false, false, `level=ERROR msg=failed name=a type=A error=broken`},
		"create fails":      {change(ddns.Create), failure, false, false, `level=ERROR msg="creating failed" name=a type=A error=broken`},
		"update fails":      {change(ddns.Update), failure, false, false, `level=ERROR msg="updating failed" name=a type=A error=broken`},
		"stopping":          {change(ddns.Update), context.Canceled, false, false, ""},
		"stopping, verbose": {change(ddns.Update), context.Canceled, false, true, `level=DEBUG msg="updating failed" name=a type=A error="context canceled"`},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			(&logger{newLogger(&out, tc.verbose), tc.dryRun}).Done(tc.change, tc.err)
			_, got, _ := strings.Cut(strings.TrimSuffix(out.String(), "\n"), " ")
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}
