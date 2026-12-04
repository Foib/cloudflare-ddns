// Package setup asks for everything needed to start and saves it.
package setup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
)

// ErrCancelled means the user chose not to go on.
var ErrCancelled = errors.New("setup was cancelled, nothing was saved")

const maxTokenAttempts = 3

// DNS is the part of the Cloudflare client that setup needs. It can only read.
type DNS interface {
	Zones(ctx context.Context) ([]cloudflare.Zone, error)
	ListRecords(ctx context.Context, zoneID, name string) ([]cloudflare.Record, error)
}

// Setup is a guided setup in a terminal.
type Setup struct {
	In         *bufio.Reader
	Out        io.Writer
	ReadSecret func() (string, error) // reads a line, showing at most its length
	NewDNS     func(config.Token) DNS
	Getenv     func(string) string
	Paths      config.Paths
}

// Run asks the questions and saves the answers. Nothing is saved before the last
// question is answered, and Cloudflare is only read.
func (s *Setup) Run(ctx context.Context) error {
	configExists, err := exists(s.Paths.Config)
	if err != nil {
		return err
	}

	tokenExists, err := exists(s.Paths.Token)
	if err != nil {
		return err
	}

	if configExists {
		s.printf(
			"There already is a configuration, which will not be changed:\n  %s\nThis only sets the API token. To start over, delete the file first.\n\n",
			s.Paths.Config,
		)
	}

	if tokenExists {
		replace, err := s.confirm("A token is already saved. Replace it?", false)
		if err != nil {
			return err
		}

		if !replace {
			return ErrCancelled
		}

		s.printf("\n")
	}

	token, dns, zones, err := s.askToken(ctx)
	if err != nil {
		return err
	}

	var text string
	if !configExists {
		if text, err = s.askRecord(ctx, dns, zones); err != nil {
			return err
		}
	}

	return s.save(token, text)
}

func (s *Setup) save(token config.Token, configText string) error {
	if err := config.SaveToken(s.Paths.Token, token); err != nil {
		return fmt.Errorf("saving the token: %w", err)
	}

	s.printf("\nSaved the token:\n  %s\n", s.Paths.Token)
	if configText != "" {
		if err := config.CreateConfig(s.Paths.Config, configText); err != nil {
			return fmt.Errorf("saving the configuration: %w", err)
		}

		s.printf("Saved the configuration:\n  %s\n", s.Paths.Config)
	}

	for _, env := range []string{config.TokenEnv, config.TokenFileEnv} {
		if s.Getenv(env) != "" {
			s.printf("\nNote: %s is set and is used instead of the saved token.\n", env)
		}
	}

	s.printf("\nNext, run: cloudflare-ddns check, then: cloudflare-ddns once\n")
	return nil
}

// askToken returns a token that Cloudflare accepts and the zones it can see.
func (s *Setup) askToken(ctx context.Context) (config.Token, DNS, []cloudflare.Zone, error) {
	s.printf(`Create an API token at https://dash.cloudflare.com/profile/api-tokens with:
  Permissions:     Zone / DNS / Edit, and Zone / Zone / Read
  Zone resources:  only the domain to update
An expired token stops updates, so set an expiry date only if you will renew it.

`)

	for attempt := 1; ; attempt++ {
		s.printf("API token: ")
		text, err := s.ReadSecret()
		s.printf("\n")
		if err != nil {
			return config.Token{}, nil, nil, err
		}

		problem := ""
		token, err := config.ParseToken(text)
		if err != nil {
			problem = err.Error()
		} else {
			dns := s.NewDNS(token)
			zones, err := dns.Zones(ctx)
			switch {
			case cloudflare.IsTokenError(err):
				problem = err.Error()

			case err != nil:
				// Asking for another token wouldn't help.
				return config.Token{}, nil, nil, err

			case len(zones) == 0:
				problem = "the token can't see any domain, it needs Zone / Zone / Read"

			default:
				if err := s.confirmZones(zones); err != nil {
					return config.Token{}, nil, nil, err
				}

				return token, dns, zones, nil
			}
		}

		s.printf("That didn't work: %s\n\n", problem)
		if attempt == maxTokenAttempts {
			return config.Token{}, nil, nil, errors.New("no working token, nothing was saved")
		}
	}
}

// confirmZones warns about a token with access to more than one zone.
func (s *Setup) confirmZones(zones []cloudflare.Zone) error {
	if len(zones) == 1 {
		s.printf("The token works for %s.\n\n", zones[0].Name)
		return nil
	}

	s.printf(
		"The token works, but it can see %d domains. If it leaks, all of them may be\naffected. A token for a single domain is safer.\n",
		len(zones),
	)

	ok, err := s.confirm("Use this token anyway?", false)
	if err != nil {
		return err
	}

	if !ok {
		return ErrCancelled
	}

	s.printf("\n")
	return nil
}

// askRecord returns the text of a configuration file.
func (s *Setup) askRecord(ctx context.Context, dns DNS, zones []cloudflare.Zone) (string, error) {
	zone, err := s.askZone(zones)
	if err != nil {
		return "", err
	}

	for {
		input, err := s.ask(fmt.Sprintf(
			"Name to update (like home for home.%s, or @ for %s itself): ",
			zone.Name, zone.Name,
		))
		if err != nil {
			return "", err
		}

		if input == "" {
			continue
		}

		name := fullName(input, zone.Name)

		ipv6, err := s.confirm("Update its IPv6 address too?", false)
		if err != nil {
			return "", err
		}

		types := []config.Type{config.A}
		if ipv6 {
			types = append(types, config.AAAA)
		}

		// The program itself has the final say on what is valid.
		text := configText(name, zone, types, false)
		if _, err := config.Parse(text); err != nil {
			s.printf("That didn't work: %v\n\n", err)
			continue
		}

		records, err := dns.ListRecords(ctx, zone.ID, name)
		if err != nil {
			return "", err
		}

		create, problem := s.review(name, types, records)
		if problem != "" {
			s.printf("%s Choose another name.\n\n", problem)
			continue
		}

		ok, err := s.confirm("Is that right?", true)
		if err != nil {
			return "", err
		}

		if ok {
			return configText(name, zone, types, create), nil
		}

		s.printf("\n")
	}
}

// review prints what later runs will do to the records. It returns whether some
// must be created, or why the name can't be used.
func (s *Setup) review(name string, types []config.Type, records []cloudflare.Record) (create bool, problem string) {
	byType := map[string][]cloudflare.Record{}
	for _, r := range records {
		byType[r.Type] = append(byType[r.Type], r)
	}

	if len(byType["CNAME"]) > 0 {
		return false, fmt.Sprintf("%s is a CNAME record, which can't be combined with an address.", name)
	}

	for _, t := range types {
		if n := len(byType[string(t)]); n > 1 {
			return false, fmt.Sprintf("%s has %d %s records, so it's unclear which one to update.", name, n, t)
		}
	}

	s.printf("\nThis will keep %s pointed at your public address:\n", name)
	for _, t := range types {
		if existing := byType[string(t)]; len(existing) == 1 {
			s.printf("  %s record: currently %s, WILL BE REPLACED\n", t, existing[0].Content)
		} else {
			create = true
			s.printf("  %s record: will be created, visible to everyone (not proxied)\n", t)
		}
	}

	return create, ""
}

func (s *Setup) askZone(zones []cloudflare.Zone) (cloudflare.Zone, error) {
	if len(zones) == 1 {
		return zones[0], nil
	}

	for i, zone := range zones {
		s.printf("  %d. %s (%s)\n", i+1, zone.Name, zone.Status)
	}

	for {
		input, err := s.ask(fmt.Sprintf("Domain (1-%d): ", len(zones)))
		if err != nil {
			return cloudflare.Zone{}, err
		}

		if n, err := strconv.Atoi(input); err == nil && n >= 1 && n <= len(zones) {
			return zones[n-1], nil
		}
	}
}

// fullName completes a name typed by the user with the zone's name.
func fullName(input, zone string) string {
	name := strings.ToLower(strings.TrimSuffix(input, "."))
	zone = strings.ToLower(zone)
	if name == "@" || name == zone {
		return zone
	}

	if strings.HasSuffix(name, "."+zone) {
		return name
	}

	return name + "." + zone
}

func configText(name string, zone cloudflare.Zone, types []config.Type, create bool) string {
	quoted := make([]string, len(types))
	for i, t := range types {
		quoted[i] = strconv.Quote(string(t))
	}

	return fmt.Sprintf(`# How often to check the public IP, in seconds. Minimum 60.
interval = 300

# The API token is stored separately, in the file "token" in this folder.

[[record]]
name = %q
types = [%s]
zone_id = %q  # %s
create = %t
`, name, strings.Join(quoted, ", "), zone.ID, zone.Name, create)
}

// ask reads a line. It fails at the end of the input, so loops can't hang.
func (s *Setup) ask(question string) (string, error) {
	s.printf("%s", question)
	line, err := s.In.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = ErrCancelled
		}

		return "", err
	}

	return strings.TrimSpace(line), nil
}

func (s *Setup) confirm(question string, byDefault bool) (bool, error) {
	options := "[y/N]"
	if byDefault {
		options = "[Y/n]"
	}

	for {
		input, err := s.ask(question + " " + options + " ")
		if err != nil {
			return false, err
		}

		switch strings.ToLower(input) {
		case "":
			return byDefault, nil

		case "y", "yes":
			return true, nil

		case "n", "no":
			return false, nil
		}
	}
}

func (s *Setup) printf(format string, args ...any) {
	fmt.Fprintf(s.Out, format, args...)
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	return err == nil, err
}
