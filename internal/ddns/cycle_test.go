package ddns

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

// fake is a DNS service, a detector and a reporter that write down every call.
type fake struct {
	records  map[string][]cloudflare.Record
	addrs    map[publicip.Family]netip.Addr
	zoneErr  error
	listErr  map[string]error
	writeErr map[string]error
	onWrite  func()

	calls   []string
	reports []string
}

func (f *fake) call(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

func (f *fake) ZoneID(_ context.Context, name string) (string, error) {
	f.call("zone %s", name)
	return "looked-up", f.zoneErr
}

func (f *fake) ListRecords(_ context.Context, zoneID, name string) ([]cloudflare.Record, error) {
	f.call("list %s %s", zoneID, name)
	return f.records[name], f.listErr[name]
}

func (f *fake) CreateRecord(_ context.Context, zoneID string, r cloudflare.Record) error {
	f.call("create %s %s %s %s", zoneID, r.Name, r.Type, r.Content)
	return f.write(r)
}

func (f *fake) UpdateRecord(_ context.Context, zoneID string, r cloudflare.Record) error {
	f.call("update %s %s %s %s %s", zoneID, r.ID, r.Name, r.Type, r.Content)
	return f.write(r)
}

func (f *fake) write(r cloudflare.Record) error {
	if f.onWrite != nil {
		f.onWrite()
	}

	return f.writeErr[r.Name]
}

func (f *fake) detect(_ context.Context, family publicip.Family) (netip.Addr, error) {
	f.call("detect %s", family)
	addr, ok := f.addrs[family]
	if !ok {
		return netip.Addr{}, errors.New("no route")
	}

	return addr, nil
}

func (f *fake) DetectionFailed(family publicip.Family, err error) {
	f.reports = append(f.reports, fmt.Sprintf("%s: %v", family, err))
}

func (f *fake) Done(c Change, err error) {
	f.reports = append(f.reports, fmt.Sprintf("%s %s %s %v", c.Name, c.Type, c.Action, err))
}

func TestCycle(t *testing.T) {
	a, both := []config.Type{config.A}, []config.Type{config.A, config.AAAA}
	dual := map[publicip.Family]netip.Addr{publicip.IPv4: addr4, publicip.IPv6: addr6}
	only4 := map[publicip.Family]netip.Addr{publicip.IPv4: addr4}
	old := func(name string) []cloudflare.Record {
		return []cloudflare.Record{{ID: "r-" + name, Type: "A", Name: name, Content: "2.2.2.2", TTL: 60}}
	}

	current := []cloudflare.Record{{ID: "r", Type: "A", Name: "a", Content: "1.1.1.1", TTL: 60, Comment: Comment}}

	tests := map[string]struct {
		f       fake
		records []config.Record
		dryRun  bool
		ok      bool
		calls   []string
		reports []string
	}{
		"update": {
			f:       fake{addrs: dual, records: map[string][]cloudflare.Record{"a": old("a")}},
			records: []config.Record{{Name: "a", Types: a}},
			ok:      true,
			calls:   []string{"detect IPv4", "zone a", "list looked-up a", "update looked-up r-a a A 1.1.1.1"},
			reports: []string{"a A update <nil>"},
		},
		"configured zone is not looked up": {
			f:       fake{addrs: dual, records: map[string][]cloudflare.Record{"a": old("a")}},
			records: []config.Record{{Name: "a", Types: a, ZoneID: "z"}},
			ok:      true,
			calls:   []string{"detect IPv4", "list z a", "update z r-a a A 1.1.1.1"},
			reports: []string{"a A update <nil>"},
		},
		"unchanged": {
			f:       fake{addrs: dual, records: map[string][]cloudflare.Record{"a": current}},
			records: []config.Record{{Name: "a", Types: a}},
			ok:      true,
			calls:   []string{"detect IPv4", "zone a", "list looked-up a"},
			reports: []string{"a A keep <nil>"},
		},
		"both types, one read": {
			f:       fake{addrs: dual, records: map[string][]cloudflare.Record{"a": old("a")}},
			records: []config.Record{{Name: "a", Types: both, Create: true}},
			ok:      true,
			calls: []string{
				"detect IPv4",
				"detect IPv6",
				"zone a",
				"list looked-up a",
				"update looked-up r-a a A 1.1.1.1",
				"create looked-up a AAAA 2606:4700::1111",
			},
			reports: []string{"a A update <nil>", "a AAAA create <nil>"},
		},
		"dry run only reads": {
			f:       fake{addrs: dual, records: map[string][]cloudflare.Record{"a": old("a")}},
			records: []config.Record{{Name: "a", Types: both, Create: true}},
			dryRun:  true,
			ok:      true,
			calls:   []string{"detect IPv4", "detect IPv6", "zone a", "list looked-up a"},
			reports: []string{"a A update <nil>", "a AAAA create <nil>"},
		},
		"dry run reports problems": {
			f:       fake{addrs: dual},
			records: []config.Record{{Name: "a", Types: a}},
			dryRun:  true,
			calls:   []string{"detect IPv4", "zone a", "list looked-up a"},
			reports: []string{"a A fail the record doesn't exist; create it, or set create = true"},
		},
		"one family unknown": {
			f:       fake{addrs: only4, records: map[string][]cloudflare.Record{"a": old("a")}},
			records: []config.Record{{Name: "a", Types: both}},
			calls: []string{
				"detect IPv4",
				"detect IPv6",
				"zone a",
				"list looked-up a",
				"update looked-up r-a a A 1.1.1.1",
			},
			reports: []string{"IPv6: no route", "a A update <nil>", "a AAAA skip " + errNoAddress.Error()},
		},
		"no address means no request": {
			f:       fake{},
			records: []config.Record{{Name: "a", Types: a}, {Name: "b", Types: a}},
			calls:   []string{"detect IPv4"},
			reports: []string{
				"IPv4: no route",
				"a A skip " + errNoAddress.Error(),
				"b A skip " + errNoAddress.Error(),
			},
		},
		"failed read doesn't stop others": {
			f: fake{
				addrs:   dual,
				records: map[string][]cloudflare.Record{"b": old("b")},
				listErr: map[string]error{"a": errors.New("403")},
			},
			records: []config.Record{{Name: "a", Types: both}, {Name: "b", Types: a}},
			calls: []string{
				"detect IPv4",
				"detect IPv6",
				"zone a",
				"list looked-up a",
				"zone b",
				"list looked-up b",
				"update looked-up r-b b A 1.1.1.1",
			},
			reports: []string{"a A fail 403", "a AAAA fail 403", "b A update <nil>"},
		},
		"failed write doesn't stop others": {
			f: fake{
				addrs:    dual,
				records:  map[string][]cloudflare.Record{"a": old("a"), "b": old("b")},
				writeErr: map[string]error{"a": errors.New("500")},
			},
			records: []config.Record{{Name: "a", Types: a}, {Name: "b", Types: a}},
			calls: []string{
				"detect IPv4",
				"zone a",
				"list looked-up a",
				"update looked-up r-a a A 1.1.1.1",
				"zone b",
				"list looked-up b",
				"update looked-up r-b b A 1.1.1.1",
			},
			reports: []string{"a A update 500", "b A update <nil>"},
		},
		"zone not found": {
			f:       fake{addrs: dual, zoneErr: errors.New("no zone")},
			records: []config.Record{{Name: "a", Types: a}},
			calls:   []string{"detect IPv4", "zone a"},
			reports: []string{"a A fail no zone"},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := &tc.f
			u := &Updater{
				Config: &config.Config{Records: tc.records},
				DNS:    f,
				Detect: f.detect,
				Report: f,
				DryRun: tc.dryRun,
			}

			if ok := u.Cycle(context.Background()); ok != tc.ok {
				t.Errorf("returned %t, want %t", ok, tc.ok)
			}

			if !reflect.DeepEqual(f.calls, tc.calls) {
				t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(f.calls, "\n"), strings.Join(tc.calls, "\n"))
			}

			if !reflect.DeepEqual(f.reports, tc.reports) {
				t.Errorf("reports:\n%s\nwant:\n%s", strings.Join(f.reports, "\n"), strings.Join(tc.reports, "\n"))
			}
		})
	}
}

func TestCycleStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fake{addrs: map[publicip.Family]netip.Addr{publicip.IPv4: addr4}, onWrite: cancel}
	rec := func(name string) config.Record {
		return config.Record{Name: name, Types: []config.Type{config.A}, Create: true}
	}

	u := &Updater{
		Config: &config.Config{Records: []config.Record{rec("a"), rec("b")}},
		DNS:    f,
		Detect: f.detect,
		Report: f,
	}

	if u.Cycle(ctx) {
		t.Error("returned true")
	}

	if len(f.reports) != 1 {
		t.Errorf("reports: %q, want only the first record", f.reports)
	}
}

func TestTypes(t *testing.T) {
	cfg := &config.Config{Records: []config.Record{
		{Types: []config.Type{config.AAAA}},
		{Types: []config.Type{config.AAAA, config.A}},
	}}

	if got := Types(cfg); !reflect.DeepEqual(got, []config.Type{config.A, config.AAAA}) {
		t.Errorf("got %v", got)
	}

	if Family(config.A) != publicip.IPv4 || Family(config.AAAA) != publicip.IPv6 {
		t.Error("wrong family")
	}
}
