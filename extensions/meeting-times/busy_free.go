package main

import "strings"

// FREE periods never subtract another source's busy time. The surrounding
// window describes the extent of supplied data, not verified attendance.
func (r *busyReader) freeBusy(c busyComponent) error {
	r.result.FreeBusy++
	fields := c.fields
	if fields["DURATION"].key != "" || fields["STATUS"].key != "" || fields["TRANSP"].key != "" {
		return errBusyFormat
	}
	bounded := fields["DTSTART"].key != ""
	if bounded != (fields["DTEND"].key != "") || !bounded && len(c.periods) == 0 {
		return errBusyFormat
	}
	var envelope interval
	if bounded {
		start, err := r.point(fields["DTSTART"], true)
		if err != nil {
			return err
		}
		end, err := r.point(fields["DTEND"], true)
		if err != nil {
			return err
		}
		if !end.at.After(start.at) {
			return errBusyFormat
		}
		envelope = interval{start.at.Unix(), end.at.Unix()}
		for _, window := range r.windows {
			if covered, ok := intersection(window, envelope); ok {
				r.published = append(r.published, covered)
			}
		}
	}
	for _, p := range c.periods {
		for name := range p.params {
			if name != "FBTYPE" && name != "VALUE" {
				return errBusyFormat
			}
		}
		if v := p.params["VALUE"]; v != "" && !strings.EqualFold(v, "PERIOD") {
			return errBusyFormat
		}
		kind := strings.ToUpper(p.params["FBTYPE"])
		if kind != "" && !propertyToken(kind) {
			return errBusyFormat
		}
		for text := range strings.SplitSeq(p.value, ",") {
			r.result.Periods++
			if r.result.Periods > maxPublishedPeriods {
				return errBusyLimit
			}
			left, right, ok := strings.Cut(text, "/")
			if !ok || left == "" || right == "" {
				return errBusyFormat
			}
			start, err := r.point(busyProperty{value: left}, true)
			if err != nil {
				return err
			}
			stop := start.at
			if strings.HasPrefix(strings.ToUpper(strings.TrimPrefix(right, "+")), "P") {
				stop, err = durationEnd(start, right)
				if err != nil {
					return err
				}
			} else {
				end, err := r.point(busyProperty{value: right}, true)
				if err != nil {
					return err
				}
				stop = end.at
			}
			if !stop.After(start.at) {
				return errBusyFormat
			}
			span := interval{start.at.Unix(), stop.Unix()}
			if bounded && (span.start < envelope.start || span.end > envelope.end) {
				return errBusyFormat
			}
			if kind == "FREE" {
				r.result.Free++
				continue
			}
			// RFC 5545 treats an unrecognized FBTYPE as BUSY.
			r.include(span)
		}
	}
	return nil
}
