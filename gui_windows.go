//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	gioapp "gioui.org/app"
	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"golang.org/x/sys/windows"

	"github.com/Foib/cloudflare-ddns/internal/config"
)

const guiAvailable = true

func showAlert(text string) {
	windows.MessageBox(0, windows.StringToUTF16Ptr(text), windows.StringToUTF16Ptr("cloudflare-ddns"),
		windows.MB_OK|windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}

// gui keeps every record up to date like run, with a tray icon that opens a
// control window. It ends the program when the user quits or ctx is cancelled.
func (a *app) gui(ctx context.Context, cfg *config.Config, creds config.Credentials, opts options, configFile string) int {
	// The records are already kept up to date if another gui runs for this user.
	// Starting it again opens its window.
	mutex, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr(`Local\cloudflare-ddns-gui`))
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if !opts.hidden && showRunning() {
			return exitOK
		}

		fmt.Fprintln(a.stderr, "cloudflare-ddns gui is already running.")
		return exitOK
	}

	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return exitFailed
	}
	defer windows.CloseHandle(mutex)

	detachConsole()

	log := newLogger(a.stderr, false)
	log.Info("started",
		"version", versionString(),
		"records", len(cfg.Records),
		"interval", cfg.Interval,
		"dry_run", opts.dryRun,
	)

	c := newController(cfg, a.newDNS(creds.Token), a.detect, &logger{log, opts.dryRun}, opts.dryRun)
	if creds.Warning != "" {
		c.note("Warning: " + creds.Warning)
	}

	u := &ui{c: c, configFile: configFile, quit: make(chan struct{})}
	c.changed = u.changed

	t, err := startTray(trayActions{
		open:      u.open,
		updateNow: c.updateNow,
		setPaused: c.setPaused,
		quit:      u.stop,
		status:    c.snapshot,
	})
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		a.alert(err.Error())
		return exitFailed
	}

	u.mu.Lock()
	u.tray = t
	u.mu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	go c.run(ctx)

	if !opts.hidden {
		u.open()
	}

	// Gio needs the main goroutine, and never gives it back.
	go func() {
		select {
		case <-ctx.Done():
		case <-u.quit:
		}

		cancel()
		t.remove()
		log.Info("stopped")
		os.Exit(exitOK)
	}()

	gioapp.Main()
	return exitOK
}

// ui is the control window, which can be opened and closed again while the
// program runs.
type ui struct {
	c          *controller
	configFile string
	quit       chan struct{}
	stopOnce   sync.Once

	mu     sync.Mutex
	tray   *tray
	window *gioapp.Window // nil while closed
	hwnd   windows.HWND   // of window, zero until known
}

// open shows the window, or brings it to the front. It doesn't block.
func (u *ui) open() {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.window != nil {
		if u.hwnd != 0 {
			raiseWindow(u.hwnd)
		}

		return
	}

	w := new(gioapp.Window)
	w.Option(
		gioapp.Title("cloudflare-ddns"),
		gioapp.Size(unit.Dp(460), unit.Dp(540)),
		gioapp.MinSize(unit.Dp(360), unit.Dp(320)),
	)

	u.window = w
	go u.run(w)
}

// stop ends the program.
func (u *ui) stop() {
	u.stopOnce.Do(func() { close(u.quit) })
}

// changed is called by the controller after the status changed.
func (u *ui) changed() {
	u.mu.Lock()
	w, t := u.window, u.tray
	u.mu.Unlock()

	if w != nil {
		w.Invalidate()
	}

	if t != nil {
		t.refresh()
	}
}

func (u *ui) run(w *gioapp.Window) {
	th := material.NewTheme()
	th.TextSize = 14
	th.ContrastBg = color.NRGBA{R: 0x1a, G: 0x5f, B: 0xb4, A: 0xff}

	v := &view{ui: u}
	v.list.Axis = layout.Vertical

	var ops op.Ops
	for {
		switch e := w.Event().(type) {
		case gioapp.Win32ViewEvent:
			u.mu.Lock()
			u.hwnd = windows.HWND(e.HWND)
			u.mu.Unlock()

		case gioapp.DestroyEvent:
			u.mu.Lock()
			u.window, u.hwnd = nil, 0
			u.mu.Unlock()
			return

		case gioapp.FrameEvent:
			gtx := gioapp.NewContext(&ops, e)
			v.layout(gtx, th, u.c.snapshot())
			e.Frame(gtx.Ops)
		}
	}
}

// view draws the window and handles its buttons.
type view struct {
	ui *ui

	list                                    widget.List
	updateBtn, pauseBtn, configBtn, quitBtn widget.Clickable
}

var (
	gray  = color.NRGBA{R: 0x5f, G: 0x63, B: 0x68, A: 0xff}
	red   = color.NRGBA{R: 0xc6, G: 0x28, B: 0x28, A: 0xff}
	light = color.NRGBA{R: 0xe8, G: 0xea, B: 0xed, A: 0xff}
)

type (
	C = layout.Context
	D = layout.Dimensions
)

func (v *view) layout(gtx C, th *material.Theme, s status) D {
	v.handle(gtx, s)

	paint.Fill(gtx.Ops, th.Bg)

	return layout.UniformInset(unit.Dp(16)).Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return v.header(gtx, th, s) }),
			layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
			layout.Flexed(1, func(gtx C) D { return v.body(gtx, th, s) }),
			layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
			layout.Rigid(func(gtx C) D { return v.buttons(gtx, th, s) }),
			layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
			layout.Rigid(text(th, material.Caption, gray, "Closing this window keeps the records up to date. Quit stops that.")),
		)
	})
}

func (v *view) handle(gtx C, s status) {
	for v.updateBtn.Clicked(gtx) {
		v.ui.c.updateNow()
	}

	for v.pauseBtn.Clicked(gtx) {
		v.ui.c.setPaused(!s.Paused)
	}

	for v.configBtn.Clicked(gtx) {
		if err := showFile(v.ui.configFile); err != nil {
			v.ui.c.note(fmt.Sprintf("Showing the configuration failed: %v", err))
		}
	}

	for v.quitBtn.Clicked(gtx) {
		v.ui.stop()
	}
}

func (v *view) header(gtx C, th *material.Theme, s status) D {
	rows := []layout.FlexChild{
		layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return dot(gtx, healthColor(s.health()), unit.Dp(12)) }),
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
				layout.Rigid(text(th, material.H6, th.Fg, s.headline())),
			)
		}),
	}

	if t := timing(s); t != "" {
		rows = append(rows, layout.Rigid(text(th, material.Caption, gray, t)))
	}

	if s.DryRun {
		rows = append(rows, layout.Rigid(text(th, material.Caption, red, "Dry run: nothing is changed at Cloudflare")))
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}

// entry is a title in bold with a line of text below it.
func entry(th *material.Theme, title, detail string, c color.NRGBA) layout.Widget {
	return func(gtx C) D {
		return layout.Inset{Bottom: unit.Dp(8)}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					l := material.Body1(th, title)
					l.Font.Weight = font.SemiBold
					return l.Layout(gtx)
				}),
				layout.Rigid(text(th, material.Body2, c, detail)),
			)
		})
	}
}

func (v *view) body(gtx C, th *material.Theme, s status) D {
	var items []layout.Widget
	heading := func(title string) {
		items = append(items, func(gtx C) D {
			return layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(4)}.Layout(gtx, func(gtx C) D {
				l := material.Body2(th, strings.ToUpper(title))
				l.Color = gray
				l.Font.Weight = font.Bold
				return l.Layout(gtx)
			})
		})
	}

	heading("Public address")
	for _, a := range s.Addresses {
		detail, c := a.Addr, th.Fg
		switch {
		case a.Err != "":
			detail, c = "unknown: "+a.Err, red

		case a.Addr == "":
			detail, c = "not known yet", gray
		}

		items = append(items, entry(th, string(a.Family), detail, c))
	}

	heading("Records")
	for _, r := range s.Records {
		c := th.Fg
		if r.Failed {
			c = red
		}

		items = append(items, entry(th, fmt.Sprintf("%s  %s", r.Name, r.Type), r.Text, c))
	}

	heading("Recent changes")
	if len(s.Events) == 0 {
		items = append(items, text(th, material.Body2, gray, "None yet"))
	}

	for _, e := range s.Events {
		c := th.Fg
		if e.Failed {
			c = red
		}

		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: unit.Dp(6)}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(text(th, material.Caption, gray, clock(e.Time))),
					layout.Rigid(text(th, material.Body2, c, e.Text)),
				)
			})
		})
	}

	return material.List(th, &v.list).Layout(gtx, len(items), func(gtx C, i int) D {
		return items[i](gtx)
	})
}

func (v *view) buttons(gtx C, th *material.Theme, s status) D {
	button := func(b *widget.Clickable, label string, primary, enabled bool) layout.FlexChild {
		return layout.Rigid(func(gtx C) D {
			if !enabled {
				gtx = gtx.Disabled()
			}

			bs := material.Button(th, b, label)
			bs.Inset = layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8), Left: unit.Dp(12), Right: unit.Dp(12)}
			if !primary {
				bs.Background = light
				bs.Color = th.Fg
			}

			return layout.Inset{Right: unit.Dp(8)}.Layout(gtx, bs.Layout)
		})
	}

	pause := "Pause"
	if s.Paused {
		pause = "Resume"
	}

	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		button(&v.updateBtn, "Update now", true, !s.Busy),
		button(&v.pauseBtn, pause, false, true),
		button(&v.configBtn, "Show configuration", false, true),
		layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Min.X, 0)} }),
		layout.Rigid(func(gtx C) D {
			bs := material.Button(th, &v.quitBtn, "Quit")
			bs.Inset = layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8), Left: unit.Dp(12), Right: unit.Dp(12)}
			bs.Background = light
			bs.Color = red
			return bs.Layout(gtx)
		}),
	)
}

// text returns a label as a widget.
func text(th *material.Theme, style func(*material.Theme, string) material.LabelStyle, c color.NRGBA, s string) layout.Widget {
	return func(gtx C) D {
		l := style(th, s)
		l.Color = c
		return l.Layout(gtx)
	}
}

func dot(gtx C, c color.NRGBA, size unit.Dp) D {
	px := gtx.Dp(size)
	r := image.Rect(0, 0, px, px)
	paint.FillShape(gtx.Ops, c, clip.Ellipse(r).Op(gtx.Ops))
	return D{Size: r.Max}
}

// timing says when the records were updated last, and when they will be next.
func timing(s status) string {
	var parts []string
	if !s.Last.IsZero() {
		parts = append(parts, "Last update "+clock(s.Last))
	}

	switch {
	case s.Busy:
	case s.Paused:
		parts = append(parts, "no updates until resumed")

	case !s.Next.IsZero():
		parts = append(parts, "next "+clock(s.Next))
	}

	return strings.Join(parts, " · ")
}

// clock formats a time briefly: today without the date.
func clock(t time.Time) string {
	now := time.Now()
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04:05")
	}

	return t.Format("Jan 2 15:04:05")
}

// showFile opens an Explorer window with the file selected.
func showFile(path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}

	// Explorer's own way of quoting, which exec.Command doesn't produce.
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + path + `"`}
	if err := cmd.Start(); err != nil {
		return err
	}

	go cmd.Wait() // Explorer's exit code means nothing
	return nil
}
