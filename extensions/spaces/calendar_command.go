package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/ical"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

const calendarHelp = `Usage:
  spaces calendar preview --trip ID --calendar NAME [--zone ZONE] [--locale LANG] < bookings.ics
  spaces calendar apply --trip ID --calendar NAME --preview VALUE --select 1,3 < bookings.ics
  spaces calendar canceled --trip ID
  spaces calendar restore --trip ID --plan ID --preview VALUE

Preview reads only. Use the same file and options for apply. Pass --calendar-wins ROWS
or --local-wins ROWS for conflicts when the preview offers the corresponding decision.
Each list takes comma-separated row numbers. Rows left out are never changed.
All commands accept --data DIR. No command contacts a calendar service.
`

type calendarCommand struct {
	action, trip, plan, token, data string
	accept, remote, local           string
	input                           travel.Import
}

func parseCalendarCommand(args []string) (calendarCommand, error) {
	if len(args) == 0 {
		return calendarCommand{}, errors.New(calendarHelp)
	}
	c := calendarCommand{action: args[0]}
	fs := flag.NewFlagSet("calendar "+c.action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&c.data, "data", "", "Spaces data directory")
	fs.StringVar(&c.trip, "trip", "", "Trip ID")
	switch c.action {
	case "preview", "apply":
		fs.StringVar(&c.input.Calendar, "calendar", "", "Calendar name")
		fs.StringVar(&c.input.FloatingZone, "zone", "", "Zone for floating times")
		fs.StringVar(&c.input.Locale, "locale", "", "Field language")
		if c.action == "apply" {
			fs.StringVar(&c.token, "preview", "", "Preview value")
			fs.StringVar(&c.accept, "select", "", "Approved rows")
			fs.StringVar(&c.remote, "calendar-wins", "", "Use calendar values for conflicting fields")
			fs.StringVar(&c.local, "local-wins", "", "Keep owner edits for conflicting fields")
		}
	case "canceled":
	case "restore":
		fs.StringVar(&c.plan, "plan", "", "Canceled plan ID")
		fs.StringVar(&c.token, "preview", "", "Restore preview value")
	default:
		return calendarCommand{}, errors.New(calendarHelp)
	}
	// Refuse repeated flags: a later value must not silently replace the
	// trip, calendar or reviewed selection.
	seen := map[string]bool{}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "" || seen[name] {
			return calendarCommand{}, errors.New(calendarHelp)
		}
		seen[name] = true
		if !hasValue {
			i++
		}
	}
	if err := fs.Parse(args[1:]); err != nil {
		return calendarCommand{}, err
	}
	if fs.NArg() != 0 || strings.TrimSpace(c.trip) == "" {
		return calendarCommand{}, errors.New(calendarHelp)
	}
	if (c.action == "apply" || c.action == "restore") && c.token == "" {
		return calendarCommand{}, travel.ErrPreviewRequired
	}
	if c.action == "restore" && c.plan == "" {
		return calendarCommand{}, travel.ErrRestore
	}
	return c, nil
}

func (c calendarCommand) selected() ([]travel.Selection, error) {
	var rows []travel.Selection
	for _, list := range []struct {
		raw      string
		decision travel.Decision
	}{
		{c.accept, travel.Accept}, {c.remote, travel.UseCalendar}, {c.local, travel.KeepLocal},
	} {
		if list.raw == "" {
			continue
		}
		for _, item := range strings.Split(list.raw, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(item))
			if err != nil || n < 1 || n > ical.MaxEvents || len(rows) >= ical.MaxEvents {
				return nil, travel.ErrSelection
			}
			rows = append(rows, travel.Selection{Row: n, Decision: list.decision})
		}
	}
	if len(rows) == 0 {
		return nil, travel.ErrSelection
	}
	return rows, nil
}

func runCalendar(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		_, err := io.WriteString(out, calendarHelp)
		return err
	}
	c, err := parseCalendarCommand(args)
	if err != nil {
		return err
	}
	if c.action == "preview" || c.action == "apply" {
		data, err := io.ReadAll(io.LimitReader(in, ical.MaxBytes+1))
		if err != nil {
			return err
		}
		if len(data) > ical.MaxBytes {
			return ical.ErrSize
		}
		c.input.Data = string(data)
	}
	var choices []travel.Selection
	if c.action == "apply" {
		choices, err = c.selected()
		if err != nil {
			return err
		}
	}
	dir, err := store.DataDir(c.data)
	if err != nil {
		return err
	}
	st := store.Open(dir)
	var response any
	run := func(b *kernel.Base, now time.Time) error {
		sp, e, err := b.Find(c.trip)
		if err != nil || e.Type != "trip" {
			return travel.ErrTrip
		}
		trip, err := travel.Open(sp, c.trip)
		if err != nil {
			return err
		}
		switch c.action {
		case "preview":
			response, err = trip.PreviewImport(c.input)
		case "apply":
			response, err = trip.ApplyImport(b, now, c.input, c.token, choices)
		case "canceled":
			response, err = trip.CanceledBookings()
		case "restore":
			response, err = trip.RestoreBooking(now, c.plan, c.token)
		}
		return err
	}
	if c.action == "apply" || c.action == "restore" {
		err = st.Update(run)
	} else {
		err = st.View(func(b *kernel.Base) error { return run(b, time.Time{}) })
	}
	if err != nil {
		return err
	}
	// Write stdout only after the durable update. A broken pipe can lose
	// the receipt, but replaying the old preview cannot repeat the write.
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(response)
}
