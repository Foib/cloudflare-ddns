//go:build live

package publicip

import (
	"context"
	"testing"
	"time"
)

// TestLiveSources asks every built-in source for real. A quorum can hide a
// source that has stopped working. Run it with:
//
//	go test -tags live -run Live -v ./internal/publicip
//
// Addresses are not printed. IPv6 fails on a network without IPv6.
func TestLiveSources(t *testing.T) {
	d := New()
	for _, family := range []Family{IPv4, IPv6} {
		t.Run(string(family), func(t *testing.T) {
			want, err := d.Detect(context.Background(), family)
			if err != nil {
				t.Fatal(err)
			}

			for _, src := range d.sources[family] {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				addr, err := ask(ctx, d.clients[family], src, family)
				cancel()
				switch {
				case err != nil:
					t.Errorf("%s: %v", src.name, err)

				case addr != want:
					t.Errorf("%s reports a different address", src.name)

				default:
					t.Logf("%s: ok", src.name)
				}
			}
		})
	}
}
