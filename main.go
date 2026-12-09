// Command cloudflare-ddns keeps Cloudflare DNS records pointed at the public IP of the network it runs on
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/ddns"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
	"github.com/Foib/cloudflare-ddns/internal/setup"
)

const (
	exitOK     = 0
	exitFailed = 1 // the command ran but did not succeed
	exitUsage  = 2 // bad arguments, configuration or token
)

const usage = `Keeps Cloudflare DNS records pointed at your public IP.

Usage:
  cloudflare-ddns setup                              ask for everything needed to start
  cloudflare-ddns check  [-config path]              check configuration, IP detection and DNS access
  cloudflare-ddns once   [-config path] [-dry-run]   update records once and exit
  cloudflare-ddns run    [-config path] [-dry-run]   keep records up to date
  cloudflare-ddns gui    [-config path] [-dry-run]   like run, with a tray icon and a control window (Windows)
  cloudflare-ddns version                            print the version

With -verbose, run also logs records that are already up to date.
With -hidden, gui starts with only the tray icon.

The API token is read from CLOUDFLARE_API_TOKEN, from the file named by
CLOUDFLARE_API_TOKEN_FILE, or from where setup saved it, in this order.
`

// version is set at release time with -ldflags "-X main.version=..."
var version = ""

// app holds what the program uses from outside, so that tests can replace it.
type app struct {
	getenv         func(string) string
	stdin          io.Reader
	stdout, stderr io.Writer
	isTerminal     func() bool
	readSecret     func() (string, error)
	paths          func() (config.Paths, error)
	detect         func(context.Context, publicip.Family) (netip.Addr, error)
	newDNS         func(config.Token) dnsClient
	alert          func(string) // shows a problem when gui can't start, may be nil
}

type dnsClient interface {
	setup.DNS
	ddns.DNS
}

func main() {
	a := &app{
		getenv:     os.Getenv,
		stdin:      os.Stdin,
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		isTerminal: isTerminal,
		readSecret: readSecret,
		paths:      config.DefaultPaths,
		detect:     publicip.New().Detect,
		newDNS:     func(token config.Token) dnsClient { return cloudflare.New(token) },
		alert:      showAlert,
	}

	os.Exit(a.run(os.Args[1:]))
}

// run executes a command line and returns the exit code.
func (a *app) run(args []string) int {
	stdout, stderr := a.stdout, a.stderr

	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}

	command, args := args[0], args[1:]

	switch command {
	case "run", "once", "check", "gui":
	case "setup", "version":
		if len(args) > 0 {
			return usageError(stderr, command+" takes no arguments")
		}

		if command == "setup" {
			return a.setup(context.Background())
		}

		fmt.Fprintln(stdout, versionString())
		return exitOK

	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return exitOK

	default:
		return usageError(stderr, fmt.Sprintf("unknown command %q", command))
	}

	opts, err := parseFlags(command, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, usage)
		return exitOK
	}

	if err != nil {
		return usageError(stderr, err.Error())
	}

	if command == "gui" && !guiAvailable {
		fmt.Fprintln(stderr, "The control window is only available on Windows. Use run instead.")
		return exitUsage
	}

	// Without a home folder, as in some services, there are no default paths.
	// That only matters if one is needed.
	paths, pathsErr := a.paths()

	// Report config and token problems together.
	cfg, cfgErr := loadConfig(opts.configPath, paths.Config, pathsErr)
	creds, tokenErr := config.LoadToken(a.getenv, paths.Token)
	if err := errors.Join(cfgErr, tokenErr); err != nil {
		fmt.Fprintln(stderr, err)

		// Started from a shortcut, gui has nowhere else to show it.
		if command == "gui" && a.alert != nil {
			a.alert(err.Error())
		}

		return exitUsage
	}

	if creds.Warning != "" {
		fmt.Fprintln(stderr, "Warning:", creds.Warning)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// After the first signal, another one ends the program at once.
	context.AfterFunc(ctx, stop)

	switch command {
	case "check":
		return a.check(ctx, cfg, creds)

	case "once":
		return a.once(ctx, cfg, creds, opts.dryRun)

	case "gui":
		configFile := opts.configPath
		if configFile == "" {
			configFile = paths.Config
		}

		return a.gui(ctx, cfg, creds, opts, configFile)

	default:
		return a.daemon(ctx, cfg, creds, opts)
	}
}

func loadConfig(path, defaultPath string, defaultErr error) (*config.Config, error) {
	if path != "" {
		return config.Load(path)
	}

	if defaultErr != nil {
		return nil, fmt.Errorf("%w; use -config", defaultErr)
	}

	cfg, err := config.Load(defaultPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no configuration at %s: run \"cloudflare-ddns setup\" or use -config", defaultPath)
	}

	return cfg, err
}

func (a *app) setup(ctx context.Context) int {
	if !a.isTerminal() {
		fmt.Fprintln(a.stderr, "setup asks questions and needs a terminal. On Windows, use PowerShell or Command Prompt.")
		return exitUsage
	}

	paths, err := a.paths()
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return exitFailed
	}

	s := &setup.Setup{
		In:         bufio.NewReader(a.stdin),
		Out:        a.stdout,
		ReadSecret: a.readSecret,
		NewDNS:     func(token config.Token) setup.DNS { return a.newDNS(token) },
		Getenv:     a.getenv,
		Paths:      paths,
	}

	if err := s.Run(ctx); err != nil {
		fmt.Fprintf(a.stderr, "\n%v\n", err)
		return exitFailed
	}

	return exitOK
}

// check prints the configuration, the detected addresses and the existing
// records. It changes nothing.
func (a *app) check(ctx context.Context, cfg *config.Config, creds config.Credentials) int {
	dns := a.newDNS(creds.Token)

	printConfig(a.stdout, cfg)
	fmt.Fprintf(a.stdout, "Token:    from %s\n", creds.Source)
	fmt.Fprintln(a.stdout, "\nConfiguration is valid.")

	code := exitOK
	for _, t := range ddns.Types(cfg) {
		family := ddns.Family(t)
		addr, err := a.detect(ctx, family)
		if err != nil {
			fmt.Fprintln(a.stderr, err)
			code = exitFailed
			continue
		}

		fmt.Fprintf(a.stdout, "Public %s address: %s\n", family, addr)
	}

	readable := true
	for _, rec := range cfg.Records {
		_, records, err := ddns.Read(ctx, dns, rec)
		if err != nil {
			fmt.Fprintf(a.stderr, "%s: %v\n", rec.Name, err)
			readable = false
			continue
		}

		if len(records) == 0 {
			fmt.Fprintf(a.stdout, "Cloudflare has no records for %s\n", rec.Name)
		}

		for _, r := range records {
			fmt.Fprintf(a.stdout, "Cloudflare has %s %s %s (ttl: %s, proxied: %t)\n",
				r.Name, r.Type, r.Content, formatTTL(r.TTL), r.Proxied)
		}
	}

	if !readable {
		return exitFailed
	}

	fmt.Fprintln(a.stdout, "The token can read DNS. Whether it can write can only be seen by changing a record.")
	return code
}

func formatTTL(ttl int) string {
	if ttl == config.TTLAuto {
		return "automatic"
	}

	return fmt.Sprint(ttl)
}

type options struct {
	configPath string // empty means the default
	dryRun     bool
	verbose    bool
	hidden     bool // gui only
}

func parseFlags(command string, args []string) (options, error) {
	var opts options

	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard) // errors and usage are printed by the caller

	flags.StringVar(&opts.configPath, "config", "", "")
	if command != "check" {
		flags.BoolVar(&opts.dryRun, "dry-run", false, "")
	}

	if command == "run" {
		flags.BoolVar(&opts.verbose, "verbose", false, "")
	}

	if command == "gui" {
		flags.BoolVar(&opts.hidden, "hidden", false, "")
	}

	if err := flags.Parse(args); err != nil {
		return options{}, err
	}

	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}

	return opts, nil
}

func usageError(stderr io.Writer, message string) int {
	fmt.Fprintf(stderr, "%s\n\n%s", message, usage)
	return exitUsage
}

func printConfig(w io.Writer, cfg *config.Config) {
	fmt.Fprintf(w, "Interval: %s\n", cfg.Interval)
	for _, rec := range cfg.Records {
		types := make([]string, len(rec.Types))
		for i, t := range rec.Types {
			types[i] = string(t)
		}

		ttl, proxied, missing := "keep", "keep", "error"
		if rec.TTL != nil {
			ttl = formatTTL(*rec.TTL)
		}

		if rec.Proxied != nil {
			proxied = fmt.Sprint(*rec.Proxied)
		}

		if rec.Create {
			missing = "create"
		}

		fmt.Fprintf(w, "Record:   %s %s (ttl: %s, proxied: %s, if missing: %s)\n",
			rec.Name, strings.Join(types, "+"), ttl, proxied, missing)
	}
}

func versionString() string {
	if version != "" {
		return version
	}

	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}

	return "unknown"
}
