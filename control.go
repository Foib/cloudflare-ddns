package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/ddns"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

// maxEvents is how many events the control window keeps.
const maxEvents = 100

// controller keeps the records up to date like the daemon, and keeps track of
// what happens for the control window. It can be paused and told to update at
// once.
type controller struct {
	updater  *ddns.Updater
	interval time.Duration
	detector ddns.Detector // the real one, wrapped by updater.Detect
	report   ddns.Reporter // also told everything, may be nil

	// changed is called after the status changed, without holding mu. It must
	// not block. Set it before run.
	changed func()

	poke chan struct{} // wakes run to look at paused and now

	mu     sync.Mutex
	status status
	now    bool // an update was asked for
}

// status is what the control window shows.
type status struct {
	DryRun    bool
	Paused    bool
	Busy      bool      // an update is running
	Last      time.Time // when the last update ended, zero before the first
	Next      time.Time // when the next update starts, zero if not planned
	Addresses []addressStatus
	Records   []recordStatus
	Events    []event // newest first
}

type addressStatus struct {
	Family publicip.Family
	Addr   string // empty if unknown
	Err    string // why it is unknown
}

type recordStatus struct {
	Name   string
	Type   config.Type
	Text   string // what happened to it last
	Failed bool
}

type event struct {
	Time   time.Time
	Text   string
	Failed bool
}

// health sums up a status.
type health int

const (
	healthUnknown health = iota // not updated yet
	healthOK
	healthFailing
	healthPaused
)

func newController(cfg *config.Config, dns ddns.DNS, detect ddns.Detector, report ddns.Reporter, dryRun bool) *controller {
	c := &controller{
		interval: cfg.Interval,
		detector: detect,
		report:   report,
		changed:  func() {},
		poke:     make(chan struct{}, 1),
	}

	c.updater = &ddns.Updater{
		Config: cfg,
		DNS:    dns,
		Detect: c.detect,
		Report: c,
		DryRun: dryRun,
	}

	c.status.DryRun = dryRun
	for _, t := range ddns.Types(cfg) {
		c.status.Addresses = append(c.status.Addresses, addressStatus{Family: ddns.Family(t)})
	}

	for _, rec := range cfg.Records {
		for _, t := range rec.Types {
			c.status.Records = append(c.status.Records, recordStatus{Name: rec.Name, Type: t, Text: "not checked yet"})
		}
	}

	return c
}

// run updates the records now, and then again and again like ddns.Loop, until
// ctx is cancelled.
func (c *controller) run(ctx context.Context) {
	failures := 0     // in a row
	var due time.Time // of the next update, zero means now

	for {
		c.mu.Lock()
		start := c.now || !c.status.Paused && !time.Now().Before(due)
		c.now = false
		c.mu.Unlock()

		if start {
			if c.cycle(ctx) {
				failures = 0
			} else {
				failures++
			}

			if ctx.Err() != nil {
				return
			}

			due = time.Now().Add(ddns.Delay(c.interval, failures))
		}

		paused := false
		c.update(func(s *status) {
			paused = s.Paused
			s.Next = time.Time{}
			if !paused {
				s.Next = due
			}
		})

		var wait <-chan time.Time
		var timer *time.Timer
		if !paused {
			timer = time.NewTimer(time.Until(due))
			wait = timer.C
		}

		select {
		case <-wait:
		case <-c.poke:
		case <-ctx.Done():
		}

		if timer != nil {
			timer.Stop()
		}

		if ctx.Err() != nil {
			return
		}
	}
}

func (c *controller) cycle(ctx context.Context) bool {
	c.update(func(s *status) { s.Busy = true })
	ok := c.updater.Cycle(ctx)
	c.update(func(s *status) {
		s.Busy = false
		s.Last = time.Now()
	})

	return ok
}

// updateNow starts an update as soon as the current one, if any, is done. It
// also works while paused.
func (c *controller) updateNow() {
	c.mu.Lock()
	c.now = true
	c.mu.Unlock()
	c.wake()
}

// setPaused stops or resumes the regular updates. A resumed controller updates
// when the paused one would have, or at once if that time is over.
func (c *controller) setPaused(paused bool) {
	c.update(func(s *status) {
		if s.Paused == paused {
			return
		}

		s.Paused = paused
		text := "Resumed"
		if paused {
			text = "Paused"
		}

		s.add(event{Time: time.Now(), Text: text})
	})

	c.wake()
}

// note adds an event.
func (c *controller) note(text string) {
	c.update(func(s *status) { s.add(event{Time: time.Now(), Text: text}) })
}

func (c *controller) wake() {
	select {
	case c.poke <- struct{}{}:
	default: // already woken
	}
}

// snapshot returns a copy of the status.
func (c *controller) snapshot() status {
	c.mu.Lock()
	defer c.mu.Unlock()

	s := c.status
	s.Addresses = slices.Clone(s.Addresses)
	s.Records = slices.Clone(s.Records)
	s.Events = slices.Clone(s.Events)
	return s
}

func (c *controller) update(f func(*status)) {
	c.mu.Lock()
	f(&c.status)
	c.mu.Unlock()
	c.changed()
}

func (c *controller) detect(ctx context.Context, family publicip.Family) (netip.Addr, error) {
	addr, err := c.detector(ctx, family)
	if ctx.Err() != nil {
		return addr, err // stopping, the result means nothing
	}

	c.update(func(s *status) {
		for i := range s.Addresses {
			a := &s.Addresses[i]
			if a.Family != family {
				continue
			}

			a.Addr, a.Err = "", ""
			if err != nil {
				a.Err = oneLine(err)
			} else {
				a.Addr = addr.String()
			}
		}
	})

	return addr, err
}

// DetectionFailed is part of ddns.Reporter. The failure is already known from
// detect.
func (c *controller) DetectionFailed(family publicip.Family, err error) {
	if c.report != nil {
		c.report.DetectionFailed(family, err)
	}
}

// Done is part of ddns.Reporter. A record that changes adds an event.
func (c *controller) Done(change ddns.Change, err error) {
	if c.report != nil {
		c.report.Done(change, err)
	}

	if errors.Is(err, context.Canceled) {
		return // stopping
	}

	text := describe(change, err, c.updater.DryRun)
	failed := err != nil

	// A dry run would make the same change every time.
	changed := !failed && !c.updater.DryRun && (change.Action == ddns.Create || change.Action == ddns.Update)

	c.update(func(s *status) {
		for i := range s.Records {
			r := &s.Records[i]
			if r.Name != change.Name || r.Type != change.Type {
				continue
			}

			if r.Text != text || changed {
				s.add(event{
					Time:   time.Now(),
					Text:   fmt.Sprintf("%s %s: %s", r.Name, r.Type, text),
					Failed: failed,
				})
			}

			r.Text, r.Failed = text, failed
		}
	})
}

func (s *status) add(e event) {
	s.Events = slices.Insert(s.Events, 0, e)
	if len(s.Events) > maxEvents {
		s.Events = s.Events[:maxEvents]
	}
}

func (s *status) health() health {
	switch {
	case s.Paused:
		return healthPaused

	case s.Last.IsZero():
		return healthUnknown
	}

	for _, r := range s.Records {
		if r.Failed {
			return healthFailing
		}
	}

	return healthOK
}

// headline sums up a status in a few words.
func (s *status) headline() string {
	if s.Busy {
		return "Updating…"
	}

	switch s.health() {
	case healthPaused:
		return "Paused"

	case healthUnknown:
		return "Not checked yet"

	case healthOK:
		if len(s.Records) == 1 {
			return "The record is up to date"
		}

		return "All records are up to date"
	}

	failed := 0
	for _, r := range s.Records {
		if r.Failed {
			failed++
		}
	}

	if len(s.Records) == 1 {
		return "The record has a problem"
	}

	return fmt.Sprintf("%d of %d records have a problem", failed, len(s.Records))
}

// oneLine returns the text of an error that may list several causes, on one line.
func oneLine(err error) string {
	return strings.ReplaceAll(err.Error(), "\n", "; ")
}
