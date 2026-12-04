package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func ptr[T any](v T) *T { return &v }

func TestParseDefaults(t *testing.T) {
	cfg, err := Parse("[[record]]\nname = \"home.example.com\"")
	if err != nil {
		t.Fatal(err)
	}

	want := &Config{
		Interval: 5 * time.Minute,
		Records:  []Record{{Name: "home.example.com", Types: []Type{A}}},
	}

	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got %+v, want %+v", cfg, want)
	}
}

func TestParseFull(t *testing.T) {
	cfg, err := Parse(`
interval = 90

[[record]]
name = "Home.Example.COM."
types = ["a", "AAAA"]
zone_id = "0123456789ABCDEF0123456789abcdef"
ttl = 60
proxied = false
create = true

[[record]]
name = "*.example.com"
proxied = true

[[record]]
name = "auto.example.com"
ttl = 1
proxied = true
`)
	if err != nil {
		t.Fatal(err)
	}

	want := &Config{
		Interval: 90 * time.Second,
		Records: []Record{
			{
				Name:    "home.example.com",
				Types:   []Type{A, AAAA},
				ZoneID:  "0123456789abcdef0123456789abcdef",
				TTL:     ptr(60),
				Proxied: ptr(false),
				Create:  true,
			},
			{Name: "*.example.com", Types: []Type{A}, TTL: ptr(1), Proxied: ptr(true)},
			{Name: "auto.example.com", Types: []Type{A}, TTL: ptr(1), Proxied: ptr(true)},
		},
	}

	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got %+v, want %+v", cfg, want)
	}
}

func TestParseErrors(t *testing.T) {
	record := func(lines string) string {
		return "[[record]]\nname = \"a.example.com\"\n" + lines
	}

	named := func(name string) string { return "[[record]]\nname = \"" + name + "\"" }

	tests := map[string]struct{ text, want string }{
		"syntax error":        {"interval = ", "toml: line 1"},
		"empty file":          {"", "no records"},
		"unknown top key":     {"intervall = 300\n" + record(""), `unknown key "intervall"`},
		"unknown record key":  {record("ttll = 60"), `unknown key "record.ttll"`},
		"token in file":       {"api_token = \"x\"\n" + record(""), TokenEnv},
		"records misspelled":  {"[[records]]\nname = \"a.example.com\"", `unknown key "records`},
		"interval string":     {"interval = \"5m\"\n" + record(""), "interval"},
		"interval fraction":   {"interval = 90.5\n" + record(""), "interval"},
		"interval short":      {"interval = 59\n" + record(""), "minimum is 60"},
		"interval negative":   {"interval = -300\n" + record(""), "too short"},
		"interval overflow":   {"interval = 9223372037\n" + record(""), "too long"},
		"name missing":        {"[[record]]\nttl = 60", "name: missing"},
		"name single label":   {named("home"), "full name"},
		"name bare wildcard":  {named("*.com"), "not a valid part"},
		"name inner wildcard": {named("a.*.example.com"), "not a valid part"},
		"name empty label":    {named("a..example.com"), "not a valid part"},
		"name space":          {named("a b.example.com"), "not a valid part"},
		"name URL":            {named("https://a.example.com"), "not a valid part"},
		"name leading hyphen": {named("-a.example.com"), "not a valid part"},
		"name long label":     {named(strings.Repeat("a", 64) + ".example.com"), "not a valid part"},
		"name too long":       {named(strings.Repeat("abcdefgh.", 29) + "com"), "longer than 253"},
		"name non-ASCII":      {named("bücher.example.com"), "punycode"},
		"types empty":         {record("types = []"), "must not be empty"},
		"types unsupported":   {record("types = [\"CNAME\"]"), `"CNAME" is not supported`},
		"types repeated":      {record("types = [\"A\", \"a\"]"), "listed twice"},
		"zone_id malformed":   {record("zone_id = \"example.com\""), "32 hexadecimal"},
		"zone_id empty":       {record("zone_id = \"\""), "32 hexadecimal"},
		"ttl zero":            {record("ttl = 0"), "ttl: 0"},
		"ttl low":             {record("ttl = 59"), "ttl: 59"},
		"ttl high":            {record("ttl = 86401"), "ttl: 86401"},
		"ttl with proxied":    {record("ttl = 60\nproxied = true"), "can't be combined"},
		"duplicate": {
			record("types = [\"A\", \"AAAA\"]") + "\n[[record]]\nname = \"A.example.com.\"\ntypes = [\"AAAA\"]",
			`record 2 ("A.example.com."): AAAA record for this name is already configured in record 1`,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(tc.text)
			if err == nil {
				t.Fatal("no error")
			}

			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestParseAllowsSameNameWithDifferentTypes(t *testing.T) {
	_, err := Parse(`
[[record]]
name = "a.example.com"
types = ["A"]
[[record]]
name = "a.example.com"
types = ["AAAA"]
`)
	if err != nil {
		t.Error(err)
	}
}

func TestParseReportsEveryError(t *testing.T) {
	_, err := Parse("interval = 1\nfoo = 1\n[[record]]\nname = \"x\"\nttl = 5")
	if err == nil {
		t.Fatal("no error")
	}

	for _, want := range []string{"interval", `"foo"`, "full name", "ttl: 5"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is missing %q", err, want)
		}
	}
}

func TestParseDoesNotPrintMisplacedToken(t *testing.T) {
	for _, text := range []string{
		"token = \"s3cret\"",
		"[[record]]\nname = \"a.example.com\"\ntoken = \"s3cret\"",
		"token = s3cret",
		"token = \"s3cret",
	} {
		_, err := Parse(text)
		if err == nil {
			t.Fatalf("%q: no error", text)
		}

		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%q: error contains the token: %v", text, err)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}

		return path
	}

	// As saved by Windows editors.
	if _, err := Load(write("bom.toml", "\ufeffinterval = 300\r\n[[record]]\r\nname = \"a.example.com\"\r\n")); err != nil {
		t.Errorf("file with BOM and CRLF: %v", err)
	}

	bad := write("bad.toml", "")
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("error should name the file, got %v", err)
	}

	if _, err := Load(filepath.Join(dir, "missing.toml")); !os.IsNotExist(err) {
		t.Errorf("got %v, want a not-exist error", err)
	}
}

func TestExampleConfigIsValid(t *testing.T) {
	if _, err := Load("../../deploy/config.example.toml"); err != nil {
		t.Error(err)
	}
}
