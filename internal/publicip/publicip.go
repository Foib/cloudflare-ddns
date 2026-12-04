// Package publicip finds the public IP address of the network the program runs
// on by asking several independent services.
package publicip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// Family is an IP address family.
type Family string

const (
	IPv4 Family = "IPv4"
	IPv6 Family = "IPv6"
)

const (
	// quorum is how many sources must report the same address. One broken
	// source can then neither change DNS nor block an update.
	quorum = 2

	defaultTimeout = 10 * time.Second
	maxReply       = 4 << 10
)

// source is a service that reports the address a request came from.
type source struct {
	name string
	url  string

	// extract finds the address in the reply. If nil, the reply is the address.
	extract func(reply string) (string, error)
}

// The sources of a family should be run by different operators, or a quorum
// means little. Check this before adding one: many similar services, among them
// icanhazip.com and api.ipify.org, are served through Cloudflare as well.
var (
	cloudflare = source{"Cloudflare", "https://api.cloudflare.com/cdn-cgi/trace", extractTrace}
	amazon     = source{"Amazon", "https://checkip.amazonaws.com/", nil} // IPv4 only
	identMe    = source{"ident.me", "https://ident.me/", nil}
	ifconfigMe = source{"ifconfig.me", "https://ifconfig.me/ip", nil}
)

// Detector finds public addresses. Use New to create one.
type Detector struct {
	sources map[Family][]source
	clients map[Family]*http.Client
	timeout time.Duration
}

// New returns a detector that uses the built-in sources.
func New() *Detector {
	return &Detector{
		sources: map[Family][]source{
			IPv4: {cloudflare, amazon, identMe},
			IPv6: {cloudflare, identMe, ifconfigMe},
		},
		clients: map[Family]*http.Client{
			IPv4: newClient("tcp4"),
			IPv6: newClient("tcp6"),
		},
		timeout: defaultTimeout,
	}
}

// newClient returns a client that only connects over the given network.
func newClient(network string) *http.Client {
	var dialer net.Dialer

	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},

			// A proxy would make the sources see the proxy's address.
			Proxy: nil,

			// A connection kept from before an address change could report the
			// old address.
			DisableKeepAlives: true,
			ForceAttemptHTTP2: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Detect returns the public address of the family. It asks every source at once
// and returns as soon as enough of them agree.
func (d *Detector) Detect(ctx context.Context, family Family) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel() // also stops sources that are no longer needed

	type result struct {
		index int
		addr  netip.Addr
		err   error
	}

	sources := d.sources[family]
	results := make(chan result, len(sources))

	for i, src := range sources {
		go func() {
			addr, err := ask(ctx, d.clients[family], src, family)
			results <- result{i, addr, err}
		}()
	}

	votes := map[netip.Addr]int{}
	outcomes := make([]error, len(sources)) // in source order, for stable messages

	for range sources {
		r := <-results
		name := sources[r.index].name

		if r.err != nil {
			outcomes[r.index] = fmt.Errorf("%s: %w", name, r.err)
			continue
		}

		outcomes[r.index] = fmt.Errorf("%s: reported %s", name, r.addr)
		votes[r.addr]++
		if votes[r.addr] >= quorum {
			return r.addr, nil
		}
	}

	return netip.Addr{}, fmt.Errorf("no %d sources agree on the public %s address:\n%w",
		quorum, family, errors.Join(outcomes...))
}

func ask(ctx context.Context, client *http.Client, src source, family Family) (netip.Addr, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.url, nil)
	if err != nil {
		return netip.Addr{}, err
	}

	resp, err := client.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return netip.Addr{}, fmt.Errorf("unexpected status %s", resp.Status)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return netip.Addr{}, err
	}

	if len(body) > maxReply {
		return netip.Addr{}, errors.New("reply is too long")
	}

	reply := string(body)
	if src.extract != nil {
		if reply, err = src.extract(reply); err != nil {
			return netip.Addr{}, err
		}
	}

	return parse(strings.TrimSpace(reply), family)
}

// extractTrace finds the ip=... line in Cloudflare's trace reply.
func extractTrace(reply string) (string, error) {
	for line := range strings.Lines(reply) {
		if value, ok := strings.CutPrefix(line, "ip="); ok {
			return value, nil
		}
	}

	return "", errors.New("reply has no ip line")
}
