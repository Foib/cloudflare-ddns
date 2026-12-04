package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"

	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/ddns"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

// daemon keeps every record up to date until ctx is cancelled. Nothing that goes
// wrong on the way ends it.
func (a *app) daemon(ctx context.Context, cfg *config.Config, creds config.Credentials, opts options) int {
	log := newLogger(a.stderr, opts.verbose)

	log.Info("started",
		"version", versionString(),
		"records", len(cfg.Records),
		"interval", cfg.Interval,
		"dry_run", opts.dryRun,
	)

	u := &ddns.Updater{
		Config: cfg,
		DNS:    a.newDNS(creds.Token),
		Detect: a.detect,
		Report: &logger{log, opts.dryRun},
		DryRun: opts.dryRun,
	}

	u.Loop(ctx)

	log.Info("stopped")
	return exitOK
}

func newLogger(w io.Writer, verbose bool) *slog.Logger {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}

	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}

type logger struct {
	log    *slog.Logger
	dryRun bool
}

func (l *logger) DetectionFailed(family publicip.Family, err error) {
	l.failure(slog.LevelError, "detecting the public address failed", err, "family", family)
}

func (l *logger) Done(change ddns.Change, err error) {
	log := []any{"name", change.Name, "type", change.Type}

	if err != nil {
		switch change.Action {
		case ddns.Skip:
			l.failure(slog.LevelWarn, "skipped", err, log...)

		case ddns.Create:
			l.failure(slog.LevelError, "creating failed", err, log...)

		case ddns.Update:
			l.failure(slog.LevelError, "updating failed", err, log...)

		default:
			l.failure(slog.LevelError, "failed", err, log...)
		}

		return
	}

	created, updated := "created", "updated"
	if l.dryRun {
		created, updated = "would create", "would update"
	}

	switch change.Action {
	case ddns.Keep:
		l.log.Debug("up to date", append(log, "address", change.Before.Content)...)

	case ddns.Create:
		l.log.Info(created, append(log, "address", change.After.Content)...)

	case ddns.Update:
		l.log.Info(updated, append(log, "change", differences(change))...)
	}
}

func (l *logger) failure(level slog.Level, message string, err error, args ...any) {
	if errors.Is(err, context.Canceled) {
		level = slog.LevelDebug // the program is being stopped
	}

	// One line per message, even for errors that list several causes.
	text := strings.ReplaceAll(err.Error(), "\n", "; ")
	l.log.Log(context.Background(), level, message, append(args, "error", text)...)
}
