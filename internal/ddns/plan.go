// Package ddns decides which DNS records have to change and changes them.
package ddns

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
)

// Action is what to do about a record.
type Action string

const (
	Keep   Action = "keep"   // it is already right
	Create Action = "create" // it doesn't exist
	Update Action = "update" // it differs
	Skip   Action = "skip"   // the public address is unknown
	Fail   Action = "fail"   // it can't be handled safely, see Change.Err
)

// Comment is set on every record that is created or updated. An existing
// record with another comment, or none, is updated to have it.
const Comment = "cf-ddns synced"

// Change is the decision about one name and type.
type Change struct {
	Name   string
	Type   config.Type
	Action Action

	Before cloudflare.Record // for Keep and Update
	After  cloudflare.Record // for Create and Update
	Err    error             // for Fail
}

// Plan decides what to do about the record of type t with a configured name.
// existing are all records with that name, of any type. An invalid addr means
// that the public address is unknown. Plan has no side effects.
func Plan(rec config.Record, t config.Type, addr netip.Addr, existing []cloudflare.Record) Change {
	change := Change{Name: rec.Name, Type: t}

	fail := func(format string, args ...any) Change {
		change.Action = Fail
		change.Err = fmt.Errorf(format, args...)
		return change
	}

	if !addr.IsValid() {
		change.Action = Skip
		return change
	}

	if addr.Is4() != (t == config.A) {
		return fail("%s is not an address for an %s record", addr, t)
	}

	var matches []cloudflare.Record
	for _, r := range existing {
		switch r.Type {
		case "CNAME":
			return fail("there is a CNAME record with this name, which can't be combined with an address")

		case string(t):
			matches = append(matches, r)
		}
	}

	switch {
	case len(matches) > 1:
		return fail("there are %d records of this type, so it's unclear which one to update", len(matches))

	case len(matches) == 1:
		return planUpdate(change, rec, addr, matches[0])

	case !rec.Create:
		return fail("the record doesn't exist; create it, or set create = true")
	}

	change.Action = Create
	change.After = cloudflare.Record{
		Type:    string(t),
		Name:    rec.Name,
		Content: addr.String(),
		TTL:     config.DefaultTTL,
	}

	apply(rec, &change.After)
	return change
}

func planUpdate(change Change, rec config.Record, addr netip.Addr, before cloudflare.Record) Change {
	after := before
	apply(rec, &after)
	if after.Proxied && after.TTL != config.TTLAuto {
		change.Action = Fail
		change.Err = fmt.Errorf(
			"ttl: %d can't be used because the record is proxied in Cloudflare; remove ttl, or set proxied = false",
			after.TTL,
		)

		return change
	}

	// An IPv6 address can be written in several ways.
	if current, err := netip.ParseAddr(before.Content); err != nil || current != addr {
		after.Content = addr.String()
	}

	change.Before, change.After = before, after
	change.Action = Update
	if after == before {
		change.Action = Keep
	}

	return change
}

// apply overrides the values that are configured, and the comment.
func apply(rec config.Record, r *cloudflare.Record) {
	r.Comment = Comment

	if rec.TTL != nil {
		r.TTL = *rec.TTL
	}

	if rec.Proxied != nil {
		r.Proxied = *rec.Proxied
	}
}

var errNoAddress = errors.New("the public address is unknown, the record was left as it is")
