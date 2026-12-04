// Package config loads and validates the configuration file and API token.
package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	DefaultInterval = 5 * time.Minute
	MinInterval     = time.Minute

	// maxIntervalSeconds is the longest interval a time.Duration can hold.
	maxIntervalSeconds = int64(math.MaxInt64 / time.Second)

	// TTLAuto is Cloudflare's value for "automatic", the only TTL a proxied
	// record can have.
	TTLAuto = 1
	MinTTL  = 60
	MaxTTL  = 86400

	// DefaultTTL is used when creating an unproxied record with no ttl set.
	DefaultTTL = 60
)

// Type is a DNS record type managed by this program.
type Type string

const (
	A    Type = "A"
	AAAA Type = "AAAA"
)

// Config is a validated configuration.
type Config struct {
	Interval time.Duration
	Records  []Record
}

// Record is one DNS name to keep up to date.
type Record struct {
	Name   string // lower case, no trailing dot
	Types  []Type
	ZoneID string // empty means look the zone up by name

	// TTL and Proxied are nil when not configured, meaning an existing record
	// keeps its value. TTL is always TTLAuto when Proxied is true.
	TTL     *int
	Proxied *bool

	Create bool
}

type rawConfig struct {
	Interval *int64      `toml:"interval"` // seconds
	Records  []rawRecord `toml:"record"`
}

type rawRecord struct {
	Name    string    `toml:"name"`
	Types   *[]string `toml:"types"`
	ZoneID  *string   `toml:"zone_id"`
	TTL     *int      `toml:"ttl"`
	Proxied *bool     `toml:"proxied"`
	Create  bool      `toml:"create"`
}

// Load reads and validates the file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	cfg, err := Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s:\n%w", path, err)
	}

	return cfg, nil
}

// Parse validates TOML text. It reports every problem it finds, not just the
// first one.
func Parse(text string) (*Config, error) {
	var raw rawConfig
	meta, err := toml.Decode(text, &raw)
	if err != nil {
		return nil, err
	}

	var errs []error
	seenKeys := map[string]bool{}
	for _, key := range meta.Undecoded() {
		// The same unknown key in several records is reported once. Only the
		// key is printed: the value might be a misplaced token.
		if name := key.String(); !seenKeys[name] {
			seenKeys[name] = true
			errs = append(errs, unknownKeyError(key))
		}
	}

	cfg := &Config{Interval: DefaultInterval}
	if raw.Interval != nil {
		cfg.Interval, err = parseInterval(*raw.Interval)
		if err != nil {
			errs = append(errs, err)
		}
	}

	if len(raw.Records) == 0 {
		errs = append(errs, errors.New("no records: add at least one [[record]]"))
	}

	owner := map[string]int{} // name+type -> record number
	for i, rr := range raw.Records {
		rec, recErrs := parseRecord(rr)

		label := fmt.Sprintf("record %d", i+1)
		if rr.Name != "" {
			label += fmt.Sprintf(" (%q)", rr.Name)
		}

		if rec.Name != "" {
			for _, t := range rec.Types {
				key := rec.Name + " " + string(t)
				if first, dup := owner[key]; dup {
					recErrs = append(recErrs, fmt.Errorf("%s record for this name is already configured in record %d", t, first))
				} else {
					owner[key] = i + 1
				}
			}
		}

		for _, e := range recErrs {
			errs = append(errs, fmt.Errorf("%s: %w", label, e))
		}

		cfg.Records = append(cfg.Records, rec)
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	return cfg, nil
}

func unknownKeyError(key toml.Key) error {
	last := strings.ToLower(key[len(key)-1])
	if strings.Contains(last, "token") || strings.Contains(last, "api_key") || strings.Contains(last, "apikey") {
		return fmt.Errorf(
			"unknown key %q: the token does not belong in this file, run \"cloudflare-ddns setup\" or use %s or %s",
			key.String(), TokenEnv, TokenFileEnv,
		)
	}

	return fmt.Errorf("unknown key %q", key.String())
}

func parseInterval(seconds int64) (time.Duration, error) {
	// Compare in seconds: a huge value would overflow a Duration.
	if minimum := int64(MinInterval / time.Second); seconds < minimum {
		return 0, fmt.Errorf("interval: %d seconds is too short, the minimum is %d", seconds, minimum)
	}

	if seconds > maxIntervalSeconds {
		return 0, fmt.Errorf("interval: %d seconds is too long, the maximum is %d", seconds, maxIntervalSeconds)
	}

	return time.Duration(seconds) * time.Second, nil
}

// parseRecord returns a record with an empty Name if the name is invalid.
func parseRecord(raw rawRecord) (Record, []error) {
	var errs []error
	rec := Record{TTL: raw.TTL, Proxied: raw.Proxied, Create: raw.Create}

	name, err := parseName(raw.Name)
	if err != nil {
		errs = append(errs, err)
	}

	rec.Name = name

	types, typeErrs := parseTypes(raw.Types)
	errs = append(errs, typeErrs...)
	rec.Types = types

	if raw.ZoneID != nil {
		if !zoneIDPattern.MatchString(*raw.ZoneID) {
			errs = append(errs, errors.New("zone_id: must be 32 hexadecimal characters, or left out to look it up"))
		}

		rec.ZoneID = strings.ToLower(*raw.ZoneID)
	}

	proxied := raw.Proxied != nil && *raw.Proxied
	switch {
	case raw.TTL == nil && proxied:
		ttl := TTLAuto
		rec.TTL = &ttl

	case raw.TTL == nil:

	case *raw.TTL != TTLAuto && (*raw.TTL < MinTTL || *raw.TTL > MaxTTL):
		errs = append(errs, fmt.Errorf("ttl: %d is not allowed, use %d for automatic or %d-%d",
			*raw.TTL, TTLAuto, MinTTL, MaxTTL))

	case *raw.TTL != TTLAuto && proxied:
		errs = append(errs, fmt.Errorf("ttl: %d can't be combined with proxied = true, use %d or leave it out",
			*raw.TTL, TTLAuto))
	}

	return rec, errs
}

func parseTypes(raw *[]string) ([]Type, []error) {
	if raw == nil {
		return []Type{A}, nil
	}

	if len(*raw) == 0 {
		return nil, []error{errors.New("types: must not be empty, leave it out for the default [\"A\"]")}
	}

	var types []Type
	var errs []error
	seen := map[Type]bool{}
	for _, s := range *raw {
		t := Type(strings.ToUpper(s))
		switch {
		case t != A && t != AAAA:
			errs = append(errs, fmt.Errorf("types: %q is not supported, use \"A\" or \"AAAA\"", s))

		case seen[t]:
			errs = append(errs, fmt.Errorf("types: %q is listed twice", s))

		default:
			seen[t] = true
			types = append(types, t)
		}
	}

	return types, errs
}

var (
	zoneIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	labelPattern  = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)
)

func parseName(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("name: missing")
	}

	for _, r := range raw {
		if r > 127 {
			return "", errors.New("name: contains non-ASCII characters, use the punycode form (xn--...)")
		}
	}

	name := strings.ToLower(strings.TrimSuffix(raw, "."))
	if len(name) > 253 {
		return "", errors.New("name: longer than 253 characters")
	}

	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		return "", errors.New("name: must be the full name, like \"home.example.com\"")
	}

	for i, label := range labels {
		if i == 0 && label == "*" && len(labels) > 2 {
			continue
		}

		if !labelPattern.MatchString(label) {
			return "", fmt.Errorf("name: %q is not a valid part of a DNS name", label)
		}
	}

	return name, nil
}
