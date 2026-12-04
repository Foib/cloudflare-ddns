//go:build live

package cloudflare

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/Foib/cloudflare-ddns/internal/config"
)

// TestLive checks this client's assumptions about the API against a real zone.
// It creates one record, changes it, and deletes it again. Set the API token as
// for the program itself, and DDNS_TEST_NAME to a name that has no records, such
// as ddns-test.example.com. Run it with:
//
//	go test -tags live -run Live -v ./internal/cloudflare
//
// The record points to 192.0.2.1 and 192.0.2.2, which are reserved for
// documentation. If the name has any records, the test stops and changes nothing.
func TestLive(t *testing.T) {
	name := os.Getenv("DDNS_TEST_NAME")
	if name == "" {
		t.Skip("DDNS_TEST_NAME is not set")
	}

	creds, err := config.LoadToken(os.Getenv, "")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	c := New(creds.Token)

	zoneID, err := c.ZoneID(ctx, name)
	if err != nil {
		t.Fatal(err)
	}

	list := func() []Record {
		t.Helper()
		records, err := c.ListRecords(ctx, zoneID, name)
		if err != nil {
			t.Fatal(err)
		}

		return records
	}

	if n := len(list()); n > 0 {
		t.Fatalf("%s already has %d records; use a name without any", name, n)
	}

	// Created directly, to check that a comment is read back and kept.
	var created struct {
		ID string `json:"id"`
	}

	const comment = "cloudflare-ddns live test, safe to delete"
	body := map[string]any{
		"type":    "A",
		"name":    name,
		"content": "192.0.2.1",
		"ttl":     60,
		"proxied": false,
		"comment": comment,
	}

	if _, err := c.call(ctx, http.MethodPost, recordsPath(zoneID), nil, body, &created); err != nil {
		t.Fatalf("creating the record: %v", err)
	}

	if created.ID == "" {
		t.Fatalf("no ID in the response; delete the record for %s by hand", name)
	}

	recordPath := recordsPath(zoneID) + "/" + url.PathEscape(created.ID)
	t.Cleanup(func() {
		// Not ctx, which is already cancelled when this runs.
		if _, err := c.call(context.Background(), http.MethodDelete, recordPath, nil, nil, nil); err != nil {
			t.Errorf("delete the record for %s by hand: %v", name, err)
		}
	})

	// Assumption: name.exact filters. Without the client's own filtering, an
	// ignored parameter would return every record in the zone.
	for filter, want := range map[string]int{name: 1, "no-such-record-" + name: 0} {
		var result []Record
		if _, err := c.call(ctx, http.MethodGet, recordsPath(zoneID), url.Values{"name.exact": {filter}}, nil, &result); err != nil {
			t.Fatal(err)
		}

		if len(result) != want {
			t.Errorf("name.exact=%s returned %d records, want %d", filter, len(result), want)
		}
	}

	read := func() Record {
		t.Helper()
		records := list()
		if len(records) != 1 || records[0].ID != created.ID {
			t.Fatalf("got %d records, want only the one created", len(records))
		}

		if records[0].Comment != comment {
			t.Errorf("comment is now %q", records[0].Comment)
		}

		return records[0]
	}

	update := func(change func(*Record)) {
		t.Helper()
		want := read()
		change(&want)
		if err := c.UpdateRecord(ctx, zoneID, want); err != nil {
			t.Fatal(err)
		}

		if got := read(); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}

	update(func(r *Record) { r.Content = "192.0.2.2" })

	// Assumption: proxied records accept a TTL of 1.
	update(func(r *Record) { r.Proxied, r.TTL = true, config.TTLAuto })
	update(func(r *Record) { r.Content = "192.0.2.1" })
	update(func(r *Record) { r.Proxied, r.TTL = false, 60 })
}
