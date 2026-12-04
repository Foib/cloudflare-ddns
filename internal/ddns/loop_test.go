package ddns

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Foib/cloudflare-ddns/internal/cloudflare"
	"github.com/Foib/cloudflare-ddns/internal/config"
	"github.com/Foib/cloudflare-ddns/internal/publicip"
)

func TestDelay(t *testing.T) {
	const s, m = time.Second, time.Minute
	tests := map[time.Duration][]time.Duration{ // by number of failures
		m:         {m, 30 * s, m, m, m},
		5 * m:     {5 * m, 30 * s, m, 2 * m, 4 * m, 5 * m, 5 * m},
		90 * s:    {90 * s, 30 * s, m, 90 * s},
		time.Hour: {time.Hour, 30 * s, m, 2 * m, 4 * m, 8 * m, 16 * m, 32 * m, time.Hour},
	}

	for interval, want := range tests {
		for failures, w := range want {
			if got := delay(interval, failures); got != w {
				t.Errorf("interval %s, %d failures: %s, want %s", interval, failures, got, w)
			}
		}

		if got := delay(interval, 1_000_000); got != interval {
			t.Errorf("interval %s, many failures: %s", interval, got)
		}
	}
}

// startLoop runs a loop with one record and returns when each cycle started.
func startLoop(ctx context.Context, detect func(n int) error) (starts *[]time.Duration, done <-chan struct{}) {
	begin := time.Now()
	starts = new([]time.Duration)
	f := &fake{records: map[string][]cloudflare.Record{"a": {{
		ID:      "r",
		Type:    "A",
		Name:    "a",
		Content: "1.1.1.1",
		TTL:     60,
	}}}}

	u := &Updater{
		Config: &config.Config{
			Interval: 5 * time.Minute,
			Records:  []config.Record{{Name: "a", Types: []config.Type{config.A}}},
		},
		DNS:    f,
		Report: f,
		Detect: func(context.Context, publicip.Family) (netip.Addr, error) {
			*starts = append(*starts, time.Since(begin))
			return addr4, detect(len(*starts))
		},
	}

	finished := make(chan struct{})
	go func() {
		u.Loop(ctx)
		close(finished)
	}()

	return starts, finished
}

func TestLoopTiming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())

		// The third to fifth cycles fail.
		starts, done := startLoop(ctx, func(n int) error {
			if n >= 3 && n <= 5 {
				return errors.New("offline")
			}

			return nil
		})

		time.Sleep(20 * time.Minute)
		cancel()
		<-done
		const s, m = time.Second, time.Minute
		want := []time.Duration{0, 5 * m, 10 * m, 10*m + 30*s, 11*m + 30*s, 13*m + 30*s, 18*m + 30*s}
		if !reflect.DeepEqual(*starts, want) {
			t.Errorf("cycles at %v, want %v", *starts, want)
		}
	})
}

func TestLoopCountsIntervalFromTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		starts, done := startLoop(ctx, func(int) error {
			time.Sleep(7 * time.Minute) // longer than the interval
			return nil
		})

		time.Sleep(25 * time.Minute)
		cancel()
		<-done
		if want := []time.Duration{0, 12 * time.Minute, 24 * time.Minute}; !reflect.DeepEqual(*starts, want) {
			t.Errorf("cycles at %v, want %v", *starts, want)
		}
	})
}

func TestLoopStopsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		starts, done := startLoop(ctx, func(int) error { return nil })
		time.Sleep(time.Minute)
		before := time.Now()
		cancel()
		<-done
		if waited := time.Since(before); waited != 0 {
			t.Errorf("took %s to stop", waited)
		}

		if len(*starts) != 1 {
			t.Errorf("%d cycles", len(*starts))
		}
	})
}

func TestLoopCancelledBeforeStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		starts, done := startLoop(ctx, func(int) error { return ctx.Err() })
		<-done
		if len(*starts) > 1 {
			t.Errorf("%d cycles", len(*starts))
		}
	})
}
