package termhost

import "strings"

// AboveScreen returns the output older than the screen, then the screen. The
// output ends with what the screen shows, so it is cut where the screen's rows
// start: the place in it where most of the screen's rows follow in order (the
// latest of equals). Blank lines are passed over, since a screen read may leave
// them out, and the screen's last rows may differ (a prompt the read shows
// without the text typed into it). No such place: all the output, then the
// screen.
func AboveScreen(out, shown []string) []string {
	var rows []string // the screen's rows with text
	for _, s := range shown {
		if s = strings.TrimRight(s, " "); s != "" {
			rows = append(rows, s)
		}
	}
	if len(rows) == 0 {
		return out
	}
	var text []int // where out has text
	for i, l := range out {
		if strings.TrimSpace(l) != "" {
			text = append(text, i)
		}
	}
	cut, best := len(out), 0
	for c := len(text) - 1; c >= 0; c-- {
		run := 0
		for run < len(rows) && c+run < len(text) && strings.TrimRight(out[text[c+run]], " ") == rows[run] {
			run++
		}
		if run > best {
			cut, best = text[c], run
		}
	}
	if best < min(2, len(rows)) {
		cut = len(out)
	}
	return append(append(make([]string, 0, cut+len(shown)), out[:cut]...), shown...)
}

// PageBefore returns the page of all right before anchor for a host that reports whether output before all[0] was
// dropped: reaching all[0] with dropped reports both atLimit and dropped (#17048).
func PageBefore(all, anchor []string, lines, loaded int, dropped bool) (text string, hasMore, atLimit, outDropped bool) {
	at := NearestBlock(all, anchor, len(all)-loaded)
	if at < 0 { // the anchor is no longer in what is kept: nothing older can be placed before it
		return "", false, dropped, dropped
	}
	if lines < 0 {
		lines = 0
	}
	start := max(at-lines, 0)
	top := start == 0 && dropped
	return strings.Join(all[start:at], "\n"), start > 0, top, top
}

// NearestBlock returns the match of block whose start is closest to want, or -1 when it does not appear.
func NearestBlock(all, block []string, want int) int {
	best := -1
	for i := len(all) - len(block); i >= 0; {
		j := FindBlock(all[:i+len(block)], block)
		if j < 0 {
			break
		}
		if best < 0 || intAbs(j-want) < intAbs(best-want) {
			best = j
		}
		i = j - 1
	}
	return best
}

func intAbs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// FindBlock returns where the lines of block start in all (the last match), or -1 if they do not appear.
func FindBlock(all, block []string) int {
	if len(block) == 0 {
		return len(all)
	}
	for i := len(all) - len(block); i >= 0; i-- {
		match := true
		for j, b := range block {
			if strings.TrimRight(all[i+j], " ") != strings.TrimRight(b, " ") {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
