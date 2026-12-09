//go:build !windows

package main

import (
	"context"

	"github.com/Foib/cloudflare-ddns/internal/config"
)

// guiAvailable says whether the gui command works on this system. Gio needs cgo
// elsewhere, and the programs are built without it.
const guiAvailable = false

func showAlert(string) {}

func (a *app) gui(context.Context, *config.Config, config.Credentials, options, string) int {
	panic("gui is not available")
}
