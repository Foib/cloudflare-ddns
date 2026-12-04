package publicip

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	tests := []struct {
		in     string
		family Family
		want   string // empty means rejected
	}{
		{"1.1.1.1", IPv4, "1.1.1.1"},
		{"::ffff:1.1.1.1", IPv4, "1.1.1.1"},
		{"100.63.255.255", IPv4, "100.63.255.255"},
		{"100.128.0.0", IPv4, "100.128.0.0"},
		{"172.32.0.0", IPv4, "172.32.0.0"},
		{"2606:4700::1111", IPv6, "2606:4700::1111"},
		{"2606:4700:0:0:0:0:0:1111", IPv6, "2606:4700::1111"},

		// Wrong family or not an address.
		{"1.1.1.1", IPv6, ""},
		{"::ffff:1.1.1.1", IPv6, ""},
		{"2606:4700::1111", IPv4, ""},
		{"", IPv4, ""},
		{"<html>", IPv4, ""},
		{"1.1.1.1, 2.2.2.2", IPv4, ""},
		{"1.1.1.1:80", IPv4, ""},

		// Not public.
		{"0.0.0.0", IPv4, ""},
		{"0.1.2.3", IPv4, ""},
		{"10.0.0.1", IPv4, ""},
		{"100.64.0.0", IPv4, ""},
		{"100.127.255.255", IPv4, ""},
		{"127.0.0.1", IPv4, ""},
		{"169.254.1.1", IPv4, ""},
		{"172.16.0.1", IPv4, ""},
		{"192.0.2.1", IPv4, ""},
		{"192.168.1.1", IPv4, ""},
		{"198.18.0.1", IPv4, ""},
		{"198.51.100.1", IPv4, ""},
		{"203.0.113.1", IPv4, ""},
		{"224.0.0.1", IPv4, ""},
		{"240.0.0.1", IPv4, ""},
		{"255.255.255.255", IPv4, ""},
		{"::", IPv6, ""},
		{"::1", IPv6, ""},
		{"64:ff9b::101:101", IPv6, ""},
		{"2001::1", IPv6, ""},
		{"2001:db8::1", IPv6, ""},
		{"2002:101:101::1", IPv6, ""},
		{"3fff::1", IPv6, ""},
		{"fd00::1", IPv6, ""},
		{"fe80::1", IPv6, ""},
		{"fe80::1%eth0", IPv6, ""},
		{"2606:4700::1111%eth0", IPv6, ""},
		{"ff02::1", IPv6, ""},
	}

	for _, tc := range tests {
		addr, err := parse(tc.in, tc.family)
		switch {
		case tc.want == "" && err == nil:
			t.Errorf("parse(%q, %s) = %s, want an error", tc.in, tc.family, addr)

		case tc.want != "" && (err != nil || addr.String() != tc.want):
			t.Errorf("parse(%q, %s) = %s, %v, want %s", tc.in, tc.family, addr, err, tc.want)
		}
	}
}

func TestExtractTrace(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		got, err := extractTrace(strings.Join([]string{"fl=1", "zip=9.9.9.9", "ip=1.1.1.1", "ts=2"}, newline))
		if err != nil || strings.TrimSpace(got) != "1.1.1.1" {
			t.Errorf("got %q, %v", got, err)
		}
	}

	if _, err := extractTrace("fl=1\n"); err == nil {
		t.Error("no error for a reply without an ip line")
	}
}

func reply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }
}

func status(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(code)
		fmt.Fprint(w, body)
	}
}

func hang(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

// newDetector returns a detector with one source per handler, named s1, s2, ...
func newDetector(t *testing.T, network string, handlers ...http.HandlerFunc) *Detector {
	d := &Detector{
		sources: map[Family][]source{},
		clients: map[Family]*http.Client{IPv4: newClient(network)},
		timeout: 5 * time.Second,
	}

	for i, handler := range handlers {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		d.sources[IPv4] = append(d.sources[IPv4], source{name: fmt.Sprintf("s%d", i+1), url: server.URL})
	}

	return d
}

func TestDetectQuorum(t *testing.T) {
	one, two, three := reply("1.1.1.1\n"), reply("2.2.2.2"), reply("3.3.3.3")
	private := reply("192.168.1.1")

	tests := map[string]struct {
		handlers []http.HandlerFunc
		want     string   // empty means an error
		wantErr  []string // parts of the error
	}{
		"all agree":           {handlers: []http.HandlerFunc{one, one, one}, want: "1.1.1.1"},
		"one disagrees":       {handlers: []http.HandlerFunc{two, one, one}, want: "1.1.1.1"},
		"one hangs":           {handlers: []http.HandlerFunc{one, hang, one}, want: "1.1.1.1"},
		"one returns 500":     {handlers: []http.HandlerFunc{one, one, status(500, "1.1.1.1")}, want: "1.1.1.1"},
		"one returns garbage": {handlers: []http.HandlerFunc{one, reply("<html>"), one}, want: "1.1.1.1"},
		"same IP, two formats": {
			handlers: []http.HandlerFunc{one, reply("::ffff:1.1.1.1"), hang},
			want:     "1.1.1.1",
		},
		"all differ": {
			handlers: []http.HandlerFunc{one, two, three},
			wantErr:  []string{"s1: reported 1.1.1.1", "s2: reported 2.2.2.2", "s3: reported 3.3.3.3"},
		},
		"one answer": {
			handlers: []http.HandlerFunc{one, status(503, ""), reply("")},
			wantErr:  []string{"s1: reported 1.1.1.1", "s2: unexpected status 503", "s3: reply is not an IP"},
		},
		"private never wins": {
			handlers: []http.HandlerFunc{private, private, private},
			wantErr:  []string{"192.168.1.1 is not a public address"},
		},
		"error bodies ignored": {
			handlers: []http.HandlerFunc{status(500, "1.1.1.1"), status(404, "1.1.1.1"), one},
			wantErr:  []string{"500", "404"},
		},
		"redirect not followed": {
			handlers: []http.HandlerFunc{status(302, "1.1.1.1"), status(302, "1.1.1.1"), one},
			wantErr:  []string{"302"},
		},
		"long reply": {
			handlers: []http.HandlerFunc{reply("1.1.1.1" + strings.Repeat(" ", maxReply)), one, two},
			wantErr:  []string{"s1: reply is too long"},
		},
		"no sources": {wantErr: []string{"no 2 sources agree"}},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			addr, err := newDetector(t, "tcp4", tc.handlers...).Detect(context.Background(), IPv4)
			if tc.want != "" {
				if err != nil || addr.String() != tc.want {
					t.Fatalf("got %s, %v, want %s", addr, err, tc.want)
				}

				if took := time.Since(start); took > 4*time.Second {
					t.Errorf("waited for an unneeded source: %s", took)
				}

				return
			}

			if err == nil {
				t.Fatalf("got %s, want an error", addr)
			}

			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestDetectTimeout(t *testing.T) {
	d := newDetector(t, "tcp4", reply("1.1.1.1"), hang, hang)
	d.timeout = 100 * time.Millisecond
	if _, err := d.Detect(context.Background(), IPv4); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want a timeout", err)
	}
}

func TestDetectCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := newDetector(t, "tcp4", hang, hang, hang)
	if _, err := d.Detect(ctx, IPv4); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want cancellation", err)
	}
}

func TestClientForcesNetwork(t *testing.T) {
	one := reply("1.1.1.1")
	if addr, err := newDetector(t, "tcp6", one, one, one).Detect(context.Background(), IPv4); err == nil {
		t.Errorf("reached IPv4 servers over tcp6: %s", addr)
	}
}

func TestClientOpensNewConnections(t *testing.T) {
	remotes := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		remotes <- r.RemoteAddr
	}))
	defer server.Close()

	client := newClient("tcp4")
	for range 2 {
		resp, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}

		resp.Body.Close()
	}

	if a, b := <-remotes, <-remotes; a == b {
		t.Errorf("connection %s was reused", a)
	}
}

func TestClientRejectsUntrustedCertificate(t *testing.T) {
	server := httptest.NewTLSServer(reply("1.1.1.1"))
	defer server.Close()

	src := source{name: "tls", url: server.URL}
	if _, err := ask(context.Background(), newClient("tcp4"), src, IPv4); err == nil {
		t.Error("accepted an untrusted certificate")
	}
}

func TestBuiltInSources(t *testing.T) {
	d := New()
	for _, family := range []Family{IPv4, IPv6} {
		if len(d.sources[family]) < quorum+1 {
			t.Errorf("%s has %d sources; one failing would block updates", family, len(d.sources[family]))
		}

		seen := map[string]bool{}
		for _, src := range d.sources[family] {
			if seen[src.name] {
				t.Errorf("%s lists %s twice", family, src.name)
			}

			seen[src.name] = true
			if !strings.HasPrefix(src.url, "https://") {
				t.Errorf("%s is not HTTPS", src.url)
			}
		}

		if d.clients[family].Transport.(*http.Transport).Proxy != nil {
			t.Errorf("%s client uses a proxy", family)
		}
	}
}
