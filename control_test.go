package main

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

// startController runs a controller for home.example.com, which fakeDNS can't
// update, and returns how many updates started.
func startController(t *testing.T, dryRun bool, detectErr error) (*controller, *atomic.Int32) {
	t.Helper()

	cfg := &config.Config{
		Interval: 5 * time.Minute,
		Records:  []config.Record{{Name: "home.example.com", Types: []config.Type{config.A}}},
	}

	cycles := new(atomic.Int32)
	detect := func(context.Context, publicip.Family) (netip.Addr, error) {
		cycles.Add(1)
		return netip.MustParseAddr("1.1.1.1"), detectErr
	}

	c := newController(cfg, fakeDNS{}, detect, nil, dryRun)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		c.run(ctx)
		close(done)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	return c, cycles
}

func TestControllerRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		c, cycles := startController(t, true, nil)

		s := c.snapshot()
		if s.Records[0].Text != "not checked yet" || s.health() != healthUnknown {
			t.Errorf("before the first update: %+v", s)
		}

		synctest.Wait()
		s = c.snapshot()

		if n := cycles.Load(); n != 1 {
			t.Fatalf("%d updates at the start", n)
		}

		if r := s.Records[0]; r.Failed || !strings.HasPrefix(r.Text, "would update (2.2.2.2 -> 1.1.1.1") {
			t.Errorf("record: %+v", r)
		}

		if s.Addresses[0].Addr != "1.1.1.1" {
			t.Errorf("addresses: %+v", s.Addresses)
		}

		if !s.Last.Equal(start) || !s.Next.Equal(start.Add(5*time.Minute)) || s.Busy {
			t.Errorf("last %s, next %s, busy %t", s.Last.Sub(start), s.Next.Sub(start), s.Busy)
		}

		if s.health() != healthOK || s.headline() != "The record is up to date" {
			t.Errorf("health %d, headline %q", s.health(), s.headline())
		}

		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if n := cycles.Load(); n != 2 {
			t.Errorf("%d updates after the interval", n)
		}

		// A dry run would update every time, which is no news.
		if n := len(c.snapshot().Events); n != 1 {
			t.Errorf("%d events", n)
		}

		time.Sleep(time.Minute)
		c.updateNow()
		synctest.Wait()
		if n := cycles.Load(); n != 3 {
			t.Errorf("%d updates after updateNow", n)
		}

		if s := c.snapshot(); !s.Next.Equal(time.Now().Add(5 * time.Minute)) {
			t.Errorf("next update in %s after updateNow", time.Until(s.Next))
		}
	})
}

func TestControllerPauses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, cycles := startController(t, true, nil)
		synctest.Wait()

		c.setPaused(true)
		synctest.Wait()

		s := c.snapshot()
		if !s.Next.IsZero() || s.headline() != "Paused" || s.health() != healthPaused {
			t.Errorf("paused: next %s, headline %q", s.Next, s.headline())
		}

		if s.Events[0].Text != "Paused" {
			t.Errorf("events: %+v", s.Events)
		}

		time.Sleep(time.Hour)
		synctest.Wait()
		if n := cycles.Load(); n != 1 {
			t.Errorf("%d updates while paused", n)
		}

		// Asked for, an update runs anyway.
		c.updateNow()
		synctest.Wait()
		if n := cycles.Load(); n != 2 {
			t.Errorf("%d updates after updateNow while paused", n)
		}

		// Resumed, the next update is due an interval after the last one.
		time.Sleep(time.Minute)
		c.setPaused(false)
		synctest.Wait()
		if n := cycles.Load(); n != 2 {
			t.Errorf("%d updates right after resuming", n)
		}

		time.Sleep(4 * time.Minute)
		synctest.Wait()
		if n := cycles.Load(); n != 3 {
			t.Errorf("%d updates an interval after the last one", n)
		}

		// Resuming after the update was due updates at once.
		c.setPaused(true)
		time.Sleep(time.Hour)
		c.setPaused(false)
		synctest.Wait()
		if n := cycles.Load(); n != 4 {
			t.Errorf("%d updates after resuming late", n)
		}
	})
}

func TestControllerFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, cycles := startController(t, false, nil)
		synctest.Wait()

		s := c.snapshot()
		if r := s.Records[0]; !r.Failed || r.Text != "updating failed: writing is not allowed" {
			t.Errorf("record: %+v", r)
		}

		if s.health() != healthFailing || s.headline() != "The record has a problem" {
			t.Errorf("health %d, headline %q", s.health(), s.headline())
		}

		if len(s.Events) != 1 || !s.Events[0].Failed || s.Events[0].Text != "home.example.com A: updating failed: writing is not allowed" {
			t.Errorf("events: %+v", s.Events)
		}

		// Failures are retried soon, and reported once while they stay the same.
		if d := s.Next.Sub(s.Last); d != 30*time.Second {
			t.Errorf("retry after %s", d)
		}

		time.Sleep(30 * time.Second)
		synctest.Wait()
		if n, events := cycles.Load(), len(c.snapshot().Events); n != 2 || events != 1 {
			t.Errorf("%d updates, %d events", n, events)
		}
	})
}

func TestControllerDetectionFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := startController(t, true, errors.New("no route\nto host"))
		synctest.Wait()

		s := c.snapshot()
		if a := s.Addresses[0]; a.Addr != "" || a.Err != "no route; to host" {
			t.Errorf("address: %+v", a)
		}

		if r := s.Records[0]; !r.Failed || !strings.HasPrefix(r.Text, "skipped: ") {
			t.Errorf("record: %+v", r)
		}
	})
}

func TestHeadline(t *testing.T) {
	recs := func(failed ...bool) []recordStatus {
		var rs []recordStatus
		for _, f := range failed {
			rs = append(rs, recordStatus{Failed: f})
		}

		return rs
	}

	last := time.Unix(1, 0)
	tests := []struct {
		status status
		want   string
	}{
		{status{Records: recs(false)}, "Not checked yet"},
		{status{Records: recs(false), Busy: true}, "Updating…"},
		{status{Records: recs(false), Last: last, Paused: true}, "Paused"},
		{status{Records: recs(false, false), Last: last}, "All records are up to date"},
		{status{Records: recs(false, true, true), Last: last}, "2 of 3 records have a problem"},
	}

	for _, test := range tests {
		if got := test.status.headline(); got != test.want {
			t.Errorf("%+v: %q, want %q", test.status, got, test.want)
		}
	}
}
