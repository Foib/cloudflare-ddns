package cloudflare

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Record is a DNS record of any type.
type Record struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
	Comment string `json:"comment"`
}

// Zone is a domain managed by Cloudflare.
type Zone struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// Zones returns every zone that the token can see.
func (c *Client) Zones(ctx context.Context) ([]Zone, error) {
	var zones []Zone
	for page := 1; ; page++ {
		query := url.Values{"page": {strconv.Itoa(page)}, "per_page": {"50"}}

		var result []Zone
		env, err := c.call(ctx, http.MethodGet, "/zones", query, nil, &result)
		if err != nil {
			return nil, err
		}

		zones = append(zones, result...)
		if page >= env.ResultInfo.TotalPages {
			return zones, nil
		}
	}
}

// ZoneID returns the ID of the zone that the record name belongs to.
func (c *Client) ZoneID(ctx context.Context, recordName string) (string, error) {
	name := strings.TrimPrefix(recordName, "*.")

	// The most specific zone wins, so start with the full name.
	for zone := name; strings.Contains(zone, "."); _, zone, _ = strings.Cut(zone, ".") {
		id, err := c.findZone(ctx, zone)
		if err != nil {
			return "", fmt.Errorf("looking up zone %s: %w", zone, err)
		}

		if id != "" {
			return id, nil
		}
	}

	return "", fmt.Errorf("no zone found for %s: the token needs Zone Read for it, or set zone_id", recordName)
}

// findZone returns an empty ID if there is no such zone.
func (c *Client) findZone(ctx context.Context, name string) (string, error) {
	c.mu.Lock()
	id, cached := c.zones[name]
	c.mu.Unlock()
	if cached {
		return id, nil
	}

	var result []Zone
	if _, err := c.call(ctx, http.MethodGet, "/zones", url.Values{"name": {name}}, nil, &result); err != nil {
		return "", err
	}

	// A name can exist in several accounts, but is active in only one.
	var all, active []string
	for _, zone := range result {
		if !strings.EqualFold(zone.Name, name) || zone.ID == "" {
			continue
		}

		all = append(all, zone.ID)
		if zone.Status == "active" {
			active = append(active, zone.ID)
		}
	}

	if len(all) > 1 {
		all = active
		if len(all) != 1 {
			return "", errors.New("there are several zones with this name, set zone_id")
		}
	}

	if len(all) == 0 {
		return "", nil
	}

	c.mu.Lock()
	c.zones[name] = all[0]
	c.mu.Unlock()

	return all[0], nil
}

// forgetZone makes the next ZoneID call look the zone up again.
func (c *Client) forgetZone(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for name, cached := range c.zones {
		if cached == id {
			delete(c.zones, name)
		}
	}
}

// ListRecords returns the records of every type that have exactly this name.
func (c *Client) ListRecords(ctx context.Context, zoneID, name string) ([]Record, error) {
	var records []Record
	for page := 1; ; page++ {
		query := url.Values{
			"name.exact": {name},
			"page":       {strconv.Itoa(page)},
			"per_page":   {"100"},
		}

		var result []Record
		env, err := c.call(ctx, http.MethodGet, recordsPath(zoneID), query, nil, &result)
		if err != nil {
			return nil, c.recordError(zoneID, err)
		}

		// The API should have filtered already. Checking again means that a
		// record with another name is never touched.
		for _, record := range result {
			if strings.EqualFold(record.Name, name) {
				records = append(records, record)
				continue
			}

			// Skipping a record that is the same name in another notation would
			// make it look missing and create a duplicate.
			if strings.Contains(name, "xn--") && !isASCII(record.Name) {
				return nil, fmt.Errorf("can't tell whether %s is the same name as %s", record.Name, name)
			}
		}

		if page >= env.ResultInfo.TotalPages {
			return records, nil
		}
	}
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return false
		}
	}

	return true
}

// CreateRecord adds a record. It is never retried: after an error that leaves
// the outcome open, list the records to see whether it was created.
func (c *Client) CreateRecord(ctx context.Context, zoneID string, record Record) error {
	record.ID = ""

	_, err := c.call(ctx, http.MethodPost, recordsPath(zoneID), nil, record, nil)
	return c.recordError(zoneID, err)
}

// UpdateRecord sets every field of Record on the record with its ID. Other
// properties of the record, such as its tags, are not sent.
func (c *Client) UpdateRecord(ctx context.Context, zoneID string, record Record) error {
	if record.ID == "" {
		return errors.New("record has no ID")
	}

	path := recordsPath(zoneID) + "/" + url.PathEscape(record.ID)
	record.ID = ""

	_, err := c.call(ctx, http.MethodPatch, path, nil, record, nil)
	return c.recordError(zoneID, err)
}

// recordError forgets the zone if it may no longer exist.
func (c *Client) recordError(zoneID string, err error) error {
	if apiErr, ok := errors.AsType[*Error](err); ok && apiErr.Status == http.StatusNotFound {
		c.forgetZone(zoneID)
	}

	return err
}

func recordsPath(zoneID string) string {
	return "/zones/" + url.PathEscape(zoneID) + "/dns_records"
}
