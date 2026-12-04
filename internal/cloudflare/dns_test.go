package cloudflare

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func zones(entries ...string) *step {
	return ok(`{"success":true,"result":[` + strings.Join(entries, ",") + `]}`)
}

func zone(id, name, status string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"status":%q}`, id, name, status)
}

func TestZoneID(t *testing.T) {
	tests := map[string]struct {
		name    string
		steps   []*step
		queries []string
		want    string
		wantErr string
	}{
		"parent": {
			"home.example.com", []*step{zones(), zones(zone("z", "example.com", "active"))},
			[]string{"home.example.com", "example.com"}, "z", "",
		},
		"most specific first": {
			"a.sub.example.com", []*step{zones(), zones(zone("z", "sub.example.com", "active"))},
			[]string{"a.sub.example.com", "sub.example.com"}, "z", "",
		},
		"zone itself": {"example.com", []*step{zones(zone("z", "example.com", "active"))}, []string{"example.com"}, "z", ""},
		"wildcard":    {"*.example.com", []*step{zones(zone("z", "example.com", "active"))}, []string{"example.com"}, "z", ""},
		"not found": {
			"a.example.com", []*step{zones(), zones()},
			[]string{"a.example.com", "example.com"}, "", "no zone found for a.example.com",
		},
		"other name in reply": {
			"example.com", []*step{zones(zone("z", "notexample.com", "active"))},
			[]string{"example.com"}, "", "no zone found",
		},
		"active one of several": {
			"example.com", []*step{zones(zone("y", "example.com", "pending"), zone("z", "example.com", "active"))},
			[]string{"example.com"}, "z", "",
		},
		"pending but only one": {"example.com", []*step{zones(zone("z", "example.com", "pending"))}, []string{"example.com"}, "z", ""},
		"several, none active": {
			"example.com", []*step{zones(zone("y", "example.com", "pending"), zone("z", "example.com", "pending"))},
			[]string{"example.com"}, "", "set zone_id",
		},
		"error": {
			"a.example.com", []*step{failed(403, "")},
			[]string{"a.example.com"}, "", "looking up zone a.example.com: Cloudflare returned 403",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, tc.steps...)
			got, err := f.ZoneID(ctx, tc.name)
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}

			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("got error %v, want %q", err, tc.wantErr)
			}

			var want []string
			for _, q := range tc.queries {
				want = append(want, "GET /zones?name="+q)
			}

			f.expect(want...)
		})
	}
}

func TestZoneIDIsCachedUntilNotFound(t *testing.T) {
	found := zones(zone(zoneID, "example.com", "active"))
	f := newFake(t, found, failed(404, ""), found)
	lookUp := func() {
		t.Helper()
		if id, err := f.ZoneID(ctx, "example.com"); err != nil || id != zoneID {
			t.Fatalf("got %q, %v", id, err)
		}
	}

	lookUp()
	lookUp()
	f.expect("GET /zones?name=example.com")

	if _, err := f.ListRecords(ctx, zoneID, "a.example.com"); err == nil {
		t.Fatal("no error")
	}

	f.expect(listGet)
	lookUp()
	f.expect("GET /zones?name=example.com")
}

func TestMissingZoneIsNotCached(t *testing.T) {
	f := newFake(t, zones(), zones(zone("z", "example.com", "active")))
	if _, err := f.ZoneID(ctx, "example.com"); err == nil {
		t.Fatal("no error")
	}

	if id, err := f.ZoneID(ctx, "example.com"); err != nil || id != "z" {
		t.Errorf("got %q, %v", id, err)
	}
}

func TestListRecords(t *testing.T) {
	// As documented, with fields this program doesn't know. The second record
	// would only be sent if the API ignored the name filter.
	f := newFake(t, ok(`{"success":true,"errors":[],"messages":[],"result":[
		{"id":"r1","type":"A","name":"A.example.com","content":"1.1.1.1","ttl":1,"proxied":true,"comment":"x","tags":["a:b"],"settings":{}},
		{"id":"r2","type":"A","name":"b.example.com","content":"2.2.2.2","ttl":60,"proxied":false},
		{"id":"r3","type":"TXT","name":"a.example.com","content":"\"text\"","ttl":300,"proxied":false}
	],"result_info":{"page":1,"per_page":100,"count":3,"total_count":3,"total_pages":1}}`))

	got, err := f.ListRecords(ctx, zoneID, "a.example.com")
	want := []Record{
		{ID: "r1", Type: "A", Name: "A.example.com", Content: "1.1.1.1", TTL: 1, Proxied: true, Comment: "x"},
		{ID: "r3", Type: "TXT", Name: "a.example.com", Content: `"text"`, TTL: 300},
	}

	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}

	f.expect(listGet)
}

func TestListRecordsReadsEveryPage(t *testing.T) {
	page := func(id string) *step {
		return ok(`{"success":true,"result":[{"id":"` + id + `","type":"A","name":"a.example.com"}],"result_info":{"total_pages":2}}`)
	}

	f := newFake(t, page("r1"), page("r2"))
	got, err := f.ListRecords(ctx, zoneID, "a.example.com")
	if err != nil || len(got) != 2 || got[0].ID != "r1" || got[1].ID != "r2" {
		t.Errorf("got %+v, %v", got, err)
	}

	f.expect(listGet, strings.Replace(listGet, "page=1&", "page=2&", 1))
}

func TestListRecordsFailsIfAnyPageFails(t *testing.T) {
	f := newFake(t, ok(`{"success":true,"result":[],"result_info":{"total_pages":2}}`), failed(400, ""))
	if got, err := f.ListRecords(ctx, zoneID, "a.example.com"); err == nil {
		t.Errorf("got %+v, want an error", got)
	}
}

func TestListRecordsRefusesOtherNotation(t *testing.T) {
	reply := ok(`{"success":true,"result":[{"id":"r1","type":"A","name":"bücher.example.com"}]}`)
	f := newFake(t, reply, reply)
	if got, err := f.ListRecords(ctx, zoneID, "xn--bcher-kva.example.com"); err == nil {
		t.Errorf("got %+v, want an error", got)
	}

	if got, err := f.ListRecords(ctx, zoneID, "a.example.com"); err != nil || len(got) != 0 {
		t.Errorf("unrelated name: got %+v, %v", got, err)
	}
}

func TestCreateRecord(t *testing.T) {
	f := newFake(t, ok(okOne))
	record := newRecord
	record.ID = "ignored"
	if err := f.CreateRecord(ctx, zoneID, record); err != nil {
		t.Error(err)
	}

	f.expect("POST " + recordsAt + ` {"type":"A","name":"a.example.com","content":"1.1.1.1","ttl":60,"proxied":false,"comment":"new"}`)
}

func TestUpdateRecord(t *testing.T) {
	f := newFake(t, ok(okOne))
	if err := f.UpdateRecord(ctx, zoneID, oldRecord); err != nil {
		t.Error(err)
	}

	f.expect("PATCH " + recordsAt + `/r1 {"type":"A","name":"a.example.com","content":"1.1.1.1","ttl":1,"proxied":true,"comment":"old"}`)

	if err := f.UpdateRecord(ctx, zoneID, newRecord); err == nil {
		t.Error("no error for a record without an ID")
	}

	f.expect()
}

func TestZonesReadsEveryPage(t *testing.T) {
	page := func(id string) *step {
		return ok(`{"success":true,"result":[` + zone(id, id+".com", "active") + `],"result_info":{"total_pages":2}}`)
	}

	f := newFake(t, page("a"), page("b"))
	got, err := f.Zones(ctx)
	want := []Zone{{"a", "a.com", "active"}, {"b", "b.com", "active"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}

	f.expect("GET /zones?page=1&per_page=50", "GET /zones?page=2&per_page=50")
}

func TestIsTokenError(t *testing.T) {
	tests := map[error]bool{
		&Error{Status: 401}: true,
		&Error{Status: 403}: true,
		&Error{Status: 400, Details: []Detail{{Code: 6003}}}:                            true,
		fmt.Errorf("wrapped: %w", &Error{Status: 400, Details: []Detail{{Code: 9106}}}): true,
		&Error{Status: 400}: false,
		&Error{Status: 500}: false,
		&RateLimitError{}:   false,
	}

	for err, want := range tests {
		if got := IsTokenError(err); got != want {
			t.Errorf("IsTokenError(%v) = %t", err, got)
		}
	}

	if IsTokenError(nil) {
		t.Error("IsTokenError(nil) = true")
	}
}
