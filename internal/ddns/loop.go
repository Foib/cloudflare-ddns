package ddns

import (
	"context"
	"time"
)

// firstRetry is the wait after a first failed cycle. It is short so that a
// machine that starts before its network is ready catches up quickly.
const firstRetry = 30 * time.Second

// Loop runs a cycle now and then again and again until ctx is cancelled. The
// interval is counted from the end of a cycle, so cycles never overlap.
func (u *Updater) Loop(ctx context.Context) {
	failures := 0 // in a row

	for {
		if u.Cycle(ctx) {
			failures = 0
		} else {
			failures++
		}

		timer := time.NewTimer(delay(u.Config.Interval, failures))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
	}
}

// delay returns how long to wait before the next cycle. It doubles with each
// failure, up to the interval, because many failures don't go away by themselves.
func delay(interval time.Duration, failures int) time.Duration {
	if failures == 0 {
		return interval
	}

	retry := firstRetry
	for i := 1; i < failures && retry < interval; i++ {
		retry *= 2
	}

	return min(retry, interval)
}
