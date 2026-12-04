package ddns

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
)

func ptr[T any](v T) *T { return &v }

var (
	addr4 = netip.MustParseAddr("1.1.1.1")
	addr6 = netip.MustParseAddr("2606:4700::1111")
)

const name = "home.example.com"

func dns(recordType, content string, ttl int, proxied bool) cloudflare.Record {
	return cloudflare.Record{ID: "id-" + recordType, Type: recordType, Name: name, Content: content, TTL: ttl, Proxied: proxied, Comment: Comment}
}

func commented(r cloudflare.Record, comment string) cloudflare.Record {
	r.Comment = comment
	return r
}

func TestPlan(t *testing.T) {
	plain := config.Record{Name: name}
	with := func(ttl *int, proxied *bool) config.Record {
		return config.Record{Name: name, TTL: ttl, Proxied: proxied}
	}

	create := func(rec config.Record) config.Record {
		rec.Create = true
		return rec
	}

	list := func(records ...cloudflare.Record) []cloudflare.Record { return records }
	none := netip.Addr{}
	created := func(recordType, content string, ttl int, proxied bool) cloudflare.Record {
		r := dns(recordType, content, ttl, proxied)
		r.ID = ""
		return r
	}

	tests := map[string]struct {
		rec      config.Record
		t        config.Type
		addr     netip.Addr
		existing []cloudflare.Record
		action   Action
		after    cloudflare.Record // for create and update
		err      string            // for fail
	}{
		// One record, all values match.
		"same":                         {plain, config.A, addr4, list(dns("A", "1.1.1.1", 300, false)), Keep, cloudflare.Record{}, ""},
		"same, proxied":                {plain, config.A, addr4, list(dns("A", "1.1.1.1", 1, true)), Keep, cloudflare.Record{}, ""},
		"same, configured":             {with(ptr(300), ptr(false)), config.A, addr4, list(dns("A", "1.1.1.1", 300, false)), Keep, cloudflare.Record{}, ""},
		"same IPv6":                    {plain, config.AAAA, addr6, list(dns("AAAA", "2606:4700::1111", 60, false)), Keep, cloudflare.Record{}, ""},
		"same IPv6 written out":        {plain, config.AAAA, addr6, list(dns("AAAA", "2606:4700:0:0:0:0:0:1111", 60, false)), Keep, cloudflare.Record{}, ""},
		"other types don't matter":     {plain, config.A, addr4, list(dns("TXT", "x", 60, false), dns("AAAA", "2606:4700::2", 60, false), dns("A", "1.1.1.1", 60, false), dns("MX", "x", 60, false)), Keep, cloudflare.Record{}, ""},
		"same with create":             {create(plain), config.A, addr4, list(dns("A", "1.1.1.1", 60, false)), Keep, cloudflare.Record{}, ""},
		"proxied with automatic ttl":   {with(ptr(1), nil), config.A, addr4, list(dns("A", "1.1.1.1", 1, true)), Keep, cloudflare.Record{}, ""},
		"unproxied with automatic ttl": {plain, config.A, addr4, list(dns("A", "1.1.1.1", 1, false)), Keep, cloudflare.Record{}, ""},

		// One record, something differs.
		"address":               {plain, config.A, addr4, list(dns("A", "2.2.2.2", 300, false)), Update, dns("A", "1.1.1.1", 300, false), ""},
		"address, proxied kept": {plain, config.A, addr4, list(dns("A", "2.2.2.2", 1, true)), Update, dns("A", "1.1.1.1", 1, true), ""},
		"IPv6 address":          {plain, config.AAAA, addr6, list(dns("AAAA", "2606:4700::2", 60, false)), Update, dns("AAAA", "2606:4700::1111", 60, false), ""},
		"unreadable address":    {plain, config.A, addr4, list(dns("A", "?", 60, false)), Update, dns("A", "1.1.1.1", 60, false), ""},
		"ttl":                   {with(ptr(60), nil), config.A, addr4, list(dns("A", "1.1.1.1", 300, false)), Update, dns("A", "1.1.1.1", 60, false), ""},
		"turn proxy on":         {with(ptr(1), ptr(true)), config.A, addr4, list(dns("A", "1.1.1.1", 300, false)), Update, dns("A", "1.1.1.1", 1, true), ""},
		"turn proxy off":        {with(nil, ptr(false)), config.A, addr4, list(dns("A", "1.1.1.1", 1, true)), Update, dns("A", "1.1.1.1", 1, false), ""},
		"proxy off, set ttl":    {with(ptr(60), ptr(false)), config.A, addr4, list(dns("A", "1.1.1.1", 1, true)), Update, dns("A", "1.1.1.1", 60, false), ""},
		"ttl of IPv6 only":      {with(ptr(60), nil), config.AAAA, addr6, list(dns("AAAA", "2606:4700:0:0:0:0:0:1111", 300, false)), Update, dns("AAAA", "2606:4700:0:0:0:0:0:1111", 60, false), ""},
		"no comment":            {plain, config.A, addr4, list(commented(dns("A", "1.1.1.1", 60, false), "")), Update, dns("A", "1.1.1.1", 60, false), ""},
		"other comment":         {plain, config.A, addr4, list(commented(dns("A", "1.1.1.1", 60, false), "mine")), Update, dns("A", "1.1.1.1", 60, false), ""},

		// None.
		"missing":                  {plain, config.A, addr4, nil, Fail, cloudflare.Record{}, "set create = true"},
		"missing, others exist":    {plain, config.A, addr4, list(dns("AAAA", "2606:4700::2", 60, false)), Fail, cloudflare.Record{}, "set create = true"},
		"create":                   {create(plain), config.A, addr4, nil, Create, created("A", "1.1.1.1", 60, false), ""},
		"create IPv6":              {create(plain), config.AAAA, addr6, list(dns("A", "2.2.2.2", 60, false)), Create, created("AAAA", "2606:4700::1111", 60, false), ""},
		"create, configured":       {create(with(ptr(120), ptr(false))), config.A, addr4, nil, Create, created("A", "1.1.1.1", 120, false), ""},
		"create proxied":           {create(with(ptr(1), ptr(true))), config.A, addr4, nil, Create, created("A", "1.1.1.1", 1, true), ""},
		"create beside other type": {create(plain), config.A, addr4, list(dns("TXT", "x", 60, false)), Create, created("A", "1.1.1.1", 60, false), ""},

		// Not safe to handle.
		"several":                  {create(plain), config.A, addr4, list(dns("A", "2.2.2.2", 60, false), dns("A", "3.3.3.3", 60, false)), Fail, cloudflare.Record{}, "2 records of this type"},
		"several, one matches":     {create(plain), config.A, addr4, list(dns("A", "1.1.1.1", 60, false), dns("A", "3.3.3.3", 60, false)), Fail, cloudflare.Record{}, "2 records of this type"},
		"CNAME":                    {create(plain), config.A, addr4, list(dns("CNAME", "example.net", 60, false)), Fail, cloudflare.Record{}, "CNAME"},
		"ttl on a proxied record":  {with(ptr(60), nil), config.A, addr4, list(dns("A", "2.2.2.2", 1, true)), Fail, cloudflare.Record{}, "is proxied in Cloudflare"},
		"address of other family":  {create(plain), config.A, addr6, nil, Fail, cloudflare.Record{}, "not an address for an A record"},
		"address of other family6": {create(plain), config.AAAA, addr4, nil, Fail, cloudflare.Record{}, "not an address for an AAAA record"},

		// Address unknown.
		"unknown":         {plain, config.A, none, list(dns("A", "2.2.2.2", 60, false)), Skip, cloudflare.Record{}, ""},
		"unknown, create": {create(plain), config.A, none, nil, Skip, cloudflare.Record{}, ""},
		"unknown, CNAME":  {plain, config.A, none, list(dns("CNAME", "x", 60, false)), Skip, cloudflare.Record{}, ""},
	}

	for testName, tc := range tests {
		t.Run(testName, func(t *testing.T) {
			got := Plan(tc.rec, tc.t, tc.addr, tc.existing)
			if got.Action != tc.action {
				t.Fatalf("got %s (%v), want %s", got.Action, got.Err, tc.action)
			}

			if got.Name != name || got.Type != tc.t {
				t.Errorf("change is for %s %s", got.Name, got.Type)
			}

			switch tc.action {
			case Create, Update:
				if got.After != tc.after {
					t.Errorf("got %+v, want %+v", got.After, tc.after)
				}

			case Fail:
				if got.Err == nil || !strings.Contains(got.Err.Error(), tc.err) {
					t.Errorf("got error %v, want it to contain %q", got.Err, tc.err)
				}
			}

			if (got.Err != nil) != (tc.action == Fail) {
				t.Errorf("unexpected error state: %v", got.Err)
			}
		})
	}
}
