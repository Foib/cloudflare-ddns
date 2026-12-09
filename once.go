package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/ddns"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

func (a *app) once(ctx context.Context, cfg *config.Config, creds config.Credentials, dryRun bool) int {
	u := &ddns.Updater{
		Config: cfg,
		DNS:    a.newDNS(creds.Token),
		Detect: a.detect,
		Report: &console{a.stdout, a.stderr, dryRun},
		DryRun: dryRun,
	}

	ok := u.Cycle(ctx)

	if ctx.Err() != nil {
		fmt.Fprintln(a.stderr, "Interrupted.")
	}

	if dryRun {
		fmt.Fprintln(a.stdout, "Dry run, nothing was changed.")
	}

	if !ok {
		return exitFailed
	}

	return exitOK
}

type console struct {
	out, err io.Writer
	dryRun   bool
}

func (c *console) DetectionFailed(_ publicip.Family, err error) {
	fmt.Fprintln(c.err, err)
}

func (c *console) Done(change ddns.Change, err error) {
	w := c.out
	if err != nil {
		w = c.err
	}

	fmt.Fprintf(w, "%s %s: %s\n", change.Name, change.Type, describe(change, err, c.dryRun))
}

// describe says what happened to a record, without its name.
func describe(change ddns.Change, err error, dryRun bool) string {
	if err != nil {
		what := "failed"
		switch change.Action {
		case ddns.Skip:
			what = "skipped"

		case ddns.Create:
			what = "creating failed"

		case ddns.Update:
			what = "updating failed"
		}

		return fmt.Sprintf("%s: %v", what, err)
	}

	created, updated := "created", "updated"
	if dryRun {
		created, updated = "would create", "would update"
	}

	switch change.Action {
	case ddns.Create:
		after := change.After
		return fmt.Sprintf("%s (%s, ttl: %s, proxied: %t)", created, after.Content, formatTTL(after.TTL), after.Proxied)

	case ddns.Update:
		return fmt.Sprintf("%s (%s)", updated, differences(change))
	}

	return fmt.Sprintf("up to date (%s)", change.Before.Content)
}

func differences(change ddns.Change) string {
	before, after := change.Before, change.After

	var parts []string
	if before.Content != after.Content {
		parts = append(parts, fmt.Sprintf("%s -> %s", before.Content, after.Content))
	}

	if before.TTL != after.TTL {
		parts = append(parts, fmt.Sprintf("ttl: %s -> %s", formatTTL(before.TTL), formatTTL(after.TTL)))
	}

	if before.Proxied != after.Proxied {
		parts = append(parts, fmt.Sprintf("proxied: %t -> %t", before.Proxied, after.Proxied))
	}

	if before.Comment != after.Comment {
		parts = append(parts, fmt.Sprintf("comment: %q -> %q", before.Comment, after.Comment))
	}

	return strings.Join(parts, ", ")
}
