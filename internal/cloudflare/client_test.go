package cloudflare

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Foib/cloudflare-ddns/internal/config"
)

const (
	okEmpty = `{"success":true,"errors":[],"result":[]}`
	okOne   = `{"success":true,"errors":[],"result":{}}`
	zoneID  = "0123456789abcdef0123456789abcdef"
)

// step is one scripted response. A nil step drops the connection.
type step struct {
	status int
	header map[string]string
	body   string
}

// fake answers requests with scripted steps and records what it received.
type fake struct {
	*Client
	t *testing.T

	mu       sync.Mutex
	steps    []*step
	requests []string // "METHOD path?query body"
	slept    []time.Duration
	clock    time.Time
}

func newFake(t *testing.T, steps ...*step) *fake {
	f := &fake{t: t, steps: steps, clock: time.Unix(1_000_000, 0)}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)

	token, err := config.ParseToken("s3cret")
	if err != nil {
		t.Fatal(err)
	}

	f.Client = New(token)
	f.baseURL = server.URL
	f.now = func() time.Time { return f.clock }
	f.sleep = func(ctx context.Context, d time.Duration) error {
		f.slept = append(f.slept, d)
		return ctx.Err()
	}

	return f
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	body, _ := io.ReadAll(r.Body)
	f.requests = append(f.requests, strings.TrimSpace(fmt.Sprintf("%s %s %s", r.Method, r.URL, body)))

	if got := r.Header.Get("Authorization"); got != "Bearer s3cret" {
		f.t.Errorf("Authorization header is %q", got)
	}

	if len(f.steps) == 0 {
		f.t.Errorf("unexpected request: %s", f.requests[len(f.requests)-1])
		w.WriteHeader(http.StatusTeapot)
		return
	}

	s := f.steps[0]
	f.steps = f.steps[1:]
	if s == nil {
		panic(http.ErrAbortHandler)
	}

	for key, value := range s.header {
		w.Header().Set(key, value)
	}

	if s.status != 0 {
		w.WriteHeader(s.status)
	}

	fmt.Fprint(w, s.body)
}

// received returns how many requests arrived since the last call to expect. The
// server records them in its own goroutine.
func (f *fake) received() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// expect checks the requests received since the last call.
func (f *fake) expect(want ...string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()

	if got := strings.Join(f.requests, "\n"); got != strings.Join(want, "\n") {
		f.t.Errorf("requests:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}

	f.requests = nil
}

func ok(body string) *step                 { return &step{body: body} }
func failed(status int, body string) *step { return &step{status: status, body: body} }

var (
	ctx       = context.Background()
	recordsAt = "/zones/" + zoneID + "/dns_records"
	listGet   = "GET " + recordsAt + "?name.exact=a.example.com&page=1&per_page=100"
	newRecord = Record{Type: "A", Name: "a.example.com", Content: "1.1.1.1", TTL: 60, Comment: "new"}
	oldRecord = Record{ID: "r1", Type: "A", Name: "a.example.com", Content: "1.1.1.1", TTL: 1, Proxied: true, Comment: "old"}
)

func TestRetries(t *testing.T) {
	list := func(f *fake) error {
		_, err := f.ListRecords(ctx, zoneID, "a.example.com")
		return err
	}

	update := func(f *fake) error { return f.UpdateRecord(ctx, zoneID, oldRecord) }
	create := func(f *fake) error { return f.CreateRecord(ctx, zoneID, newRecord) }
	unavailable := failed(503, "<html>")

	tests := map[string]struct {
		call     func(*fake) error
		steps    []*step
		requests int
		wantErr  string // empty means success
	}{
		"GET after 5xx":            {list, []*step{unavailable, unavailable, ok(okEmpty)}, 3, ""},
		"GET after lost response":  {list, []*step{nil, ok(okEmpty)}, 2, ""},
		"GET gives up":             {list, []*step{unavailable, unavailable, unavailable}, 3, "tried 3 times"},
		"PATCH after 5xx":          {update, []*step{unavailable, ok(okOne)}, 2, ""},
		"PATCH after lost reply":   {update, []*step{nil, ok(okOne)}, 2, ""},
		"POST not after 5xx":       {create, []*step{unavailable}, 1, "may have taken effect"},
		"POST not after lost":      {create, []*step{nil}, 1, "may have taken effect"},
		"not after 400":            {list, []*step{failed(400, `{"success":false,"errors":[{"code":9000,"message":"bad name"}]}`)}, 1, "bad name (code 9000)"},
		"not after 401":            {list, []*step{failed(401, `{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`)}, 1, "Zone Read"},
		"not after 403":            {update, []*step{failed(403, "")}, 1, "DNS Write"},
		"not after bad headers":    {list, []*step{failed(400, `{"success":false,"errors":[{"code":6003,"message":"Invalid request headers"}]}`)}, 1, "check that the token is valid"},
		"not after malformed JSON": {list, []*step{ok("<html>")}, 1, "unexpected response"},
		"not after wrong shape":    {list, []*step{ok(`{"success":true,"result":{"id":1}}`)}, 1, "unexpected response"},
		"not after missing result": {list, []*step{ok(`{"success":true}`)}, 1, "unexpected response"},
		"not after false success":  {list, []*step{ok(`{"success":false,"errors":[{"code":7,"message":"nope"}]}`)}, 1, "nope (code 7)"},
		"not after redirect":       {list, []*step{{status: 302, header: map[string]string{"Location": "/elsewhere"}}}, 1, "302"},
		"not after long response":  {list, []*step{ok(strings.Repeat(" ", maxResponse+1))}, 1, "too long"},
		"not after 429":            {list, []*step{failed(429, "")}, 1, "rate limit"},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, tc.steps...)
			err := tc.call(f)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Errorf("unexpected error: %v", err)

			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Errorf("got error %v, want it to contain %q", err, tc.wantErr)
			}

			if err != nil && strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error contains the token: %v", err)
			}

			if got := f.received(); got != tc.requests {
				t.Errorf("%d requests, want %d", got, tc.requests)
			}

			for i, d := range f.slept {
				if limit := firstBackoff << i; d < limit/2 || d > limit {
					t.Errorf("backoff %d is %s, want %s-%s", i+1, d, limit/2, limit)
				}
			}
		})
	}
}

func TestRetryStopsWhenCancelled(t *testing.T) {
	f := newFake(t, failed(503, ""))
	ctx, cancel := context.WithCancel(ctx)
	f.sleep = func(context.Context, time.Duration) error {
		cancel()
		return ctx.Err()
	}

	if _, err := f.ListRecords(ctx, zoneID, "a.example.com"); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want cancellation", err)
	}

	f.expect(listGet)
}

func TestAttemptTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	f := newFake(t)
	f.baseURL = server.URL
	f.timeout = 50 * time.Millisecond
	_, err := f.ListRecords(ctx, zoneID, "a.example.com")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "tried 3 times") {
		t.Errorf("got %v, want three timeouts", err)
	}
}

// TestConnectionsAreNotReused covers both protocols; Cloudflare uses HTTP/2.
func TestConnectionsAreNotReused(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		remotes := make(chan string, 2)
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.ProtoMajor == 2) != http2 {
				t.Errorf("request used %s", r.Proto)
			}

			remotes <- r.RemoteAddr
			fmt.Fprint(w, okEmpty)
		}))

		server.EnableHTTP2 = http2
		server.StartTLS()
		defer server.Close()

		f := newFake(t)
		f.baseURL = server.URL
		f.http = server.Client()
		for range 2 {
			if _, err := f.ListRecords(ctx, zoneID, "a.example.com"); err != nil {
				t.Fatal(err)
			}
		}

		if a, b := <-remotes, <-remotes; a == b {
			t.Errorf("HTTP/2 %t: connection %s was reused", http2, a)
		}
	}
}

func TestSleep(t *testing.T) {
	if err := sleep(ctx, time.Millisecond); err != nil {
		t.Error(err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := sleep(cancelled, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want cancellation", err)
	}
}

func TestRateLimitPause(t *testing.T) {
	tests := map[string]struct {
		retryAfter string
		want       time.Duration
	}{
		"from header":  {"17", 17 * time.Second},
		"missing":      {"", defaultPause},
		"not a number": {"soon", defaultPause},
		"negative":     {"-5", defaultPause},
		"excessive":    {"9999999999", maxPause},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			limited := &step{status: 429, header: map[string]string{"Retry-After": tc.retryAfter}}
			f := newFake(t, limited, ok(okEmpty))
			start := f.clock
			list := func() error {
				_, err := f.ListRecords(ctx, zoneID, "a.example.com")
				return err
			}

			err := list()
			limit, isLimit := errors.AsType[*RateLimitError](err)
			if !isLimit || !limit.Until.Equal(start.Add(tc.want)) {
				t.Fatalf("got %v, want a pause of %s", err, tc.want)
			}

			// Writes are held back too, without sending anything.
			f.clock = start.Add(tc.want - time.Second)
			if err := f.CreateRecord(ctx, zoneID, newRecord); !errors.As(err, &limit) {
				t.Errorf("got %v, want a rate limit error", err)
			}

			if got := f.received(); got != 1 {
				t.Errorf("%d requests during the pause, want none", got-1)
			}

			f.clock = start.Add(tc.want)
			if err := list(); err != nil {
				t.Errorf("after the pause: %v", err)
			}
		})
	}
}
