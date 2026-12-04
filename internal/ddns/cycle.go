package ddns

import (
	"context"
	"net/netip"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

// DNS is the part of the Cloudflare client that is needed. It can't delete.
type DNS interface {
	ZoneID(ctx context.Context, recordName string) (string, error)
	ListRecords(ctx context.Context, zoneID, name string) ([]cloudflare.Record, error)
	CreateRecord(ctx context.Context, zoneID string, record cloudflare.Record) error
	UpdateRecord(ctx context.Context, zoneID string, record cloudflare.Record) error
}

// Detector finds the public address of a family.
type Detector func(context.Context, publicip.Family) (netip.Addr, error)

// Reporter is told what happens during a cycle.
type Reporter interface {
	// DetectionFailed is called at most once per family.
	DetectionFailed(publicip.Family, error)

	// Done is called for every configured name and type. A non-nil error means
	// that the record is not known to be up to date. In a dry run, the change
	// was not applied.
	Done(Change, error)
}

// Updater keeps records up to date.
type Updater struct {
	Config *config.Config
	DNS    DNS
	Detect Detector
	Report Reporter
	DryRun bool
}

// Cycle checks every record once and applies what has to change. A failing
// record doesn't stop the others. It returns whether all of them are fine.
func (u *Updater) Cycle(ctx context.Context) bool {
	addrs := u.detect(ctx)
	ok := true

	for _, rec := range u.Config.Records {
		if ctx.Err() != nil {
			return false
		}

		if !u.record(ctx, rec, addrs) {
			ok = false
		}
	}

	return ok
}

// detect finds the addresses that are needed. Unknown ones are left out.
func (u *Updater) detect(ctx context.Context) map[config.Type]netip.Addr {
	addrs := map[config.Type]netip.Addr{}
	for _, t := range Types(u.Config) {
		addr, err := u.Detect(ctx, Family(t))
		if err != nil {
			u.Report.DetectionFailed(Family(t), err)
			continue
		}

		addrs[t] = addr
	}

	return addrs
}

func (u *Updater) record(ctx context.Context, rec config.Record, addrs map[config.Type]netip.Addr) bool {
	known := false
	for _, t := range rec.Types {
		known = known || addrs[t].IsValid()
	}

	var zoneID string
	var existing []cloudflare.Record

	if known { // otherwise there is nothing to decide
		var err error
		zoneID, existing, err = Read(ctx, u.DNS, rec)
		if err != nil {
			for _, t := range rec.Types {
				u.Report.Done(Change{Name: rec.Name, Type: t, Action: Fail, Err: err}, err)
			}

			return false
		}
	}

	ok := true
	for _, t := range rec.Types {
		change := Plan(rec, t, addrs[t], existing)
		err := u.apply(ctx, zoneID, change)
		if err != nil {
			ok = false
		}

		u.Report.Done(change, err)
	}

	return ok
}

func (u *Updater) apply(ctx context.Context, zoneID string, change Change) error {
	switch change.Action {
	case Fail:
		return change.Err

	case Skip:
		return errNoAddress

	case Keep:
		return nil
	}

	if u.DryRun {
		return nil
	}

	if change.Action == Create {
		return u.DNS.CreateRecord(ctx, zoneID, change.After)
	}

	return u.DNS.UpdateRecord(ctx, zoneID, change.After)
}

// Reader is the part of DNS that Read needs.
type Reader interface {
	ZoneID(ctx context.Context, recordName string) (string, error)
	ListRecords(ctx context.Context, zoneID, name string) ([]cloudflare.Record, error)
}

// Read returns the zone of a configured name, and its existing records of any
// type.
func Read(ctx context.Context, dns Reader, rec config.Record) (string, []cloudflare.Record, error) {
	zoneID := rec.ZoneID
	if zoneID == "" {
		var err error
		if zoneID, err = dns.ZoneID(ctx, rec.Name); err != nil {
			return "", nil, err
		}
	}

	records, err := dns.ListRecords(ctx, zoneID, rec.Name)
	return zoneID, records, err
}

// Types returns the record types that are configured anywhere, A first.
func Types(cfg *config.Config) []config.Type {
	used := map[config.Type]bool{}
	for _, rec := range cfg.Records {
		for _, t := range rec.Types {
			used[t] = true
		}
	}

	var types []config.Type
	for _, t := range []config.Type{config.A, config.AAAA} {
		if used[t] {
			types = append(types, t)
		}
	}

	return types
}

// Family returns the address family of a record type.
func Family(t config.Type) publicip.Family {
	if t == config.A {
		return publicip.IPv4
	}

	return publicip.IPv6
}
