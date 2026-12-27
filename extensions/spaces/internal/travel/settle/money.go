// Package settle computes a single trip's balances in the unit chosen by
// the space. It has no account access and never sends payments.
package settle

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxMembers        = 12
	MaxEntries        = 5000
	MaxPayments       = 32
	MaxWeight         = 10000
	maxCharge   int64 = 999_999_999_999
	maxTransfer       = maxCharge * MaxEntries
)

var (
	ErrGroup   = errors.New("Use 2 to 12 distinct short traveler names and 0 to 3 decimal places.")
	ErrPrice   = errors.New("Use a price that fits this trip's decimal places and amount limit.")
	ErrSplit   = errors.New("Check the payer, shares and exact expense total.")
	ErrPayment = errors.New("Check both travelers and the amount still owed.")
	ErrLimit   = errors.New("This ledger has reached its record limit.")
)

type Group struct {
	Names  []string `json:"names"`
	Places int      `json:"places"`
}

// Numbers are one-based positions in a stable roster. Names are for
// display only. No login or external account is needed.
func (g Group) Valid() bool {
	if g.Places < 0 || g.Places > 3 || len(g.Names) < 2 || len(g.Names) > MaxMembers {
		return false
	}
	for i, name := range g.Names {
		if name == "" || name != strings.TrimSpace(name) || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 24 {
			return false
		}
		for _, r := range name {
			if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
				return false
			}
		}
		for _, prior := range g.Names[:i] {
			if strings.EqualFold(name, prior) {
				return false
			}
		}
	}
	return true
}

func (g Group) has(member int) bool { return member >= 1 && member <= len(g.Names) }

// Parse the stored decimal spelling and reject a price that needs
// rounding. The only rounding in a ledger is division among travelers.
func minor(s string, places int, limit int64) (int64, error) {
	if places < 0 || places > 3 || len(s) == 0 || len(s) > 32 {
		return 0, ErrPrice
	}
	negative := s[0] == '-'
	s = strings.TrimPrefix(s, "-")
	whole, tail, dot := strings.Cut(s, ".")
	if whole == "" || dot && tail == "" {
		return 0, ErrPrice
	}
	for _, r := range whole + tail {
		if r < '0' || r > '9' {
			return 0, ErrPrice
		}
	}
	tail = strings.TrimRight(tail, "0")
	if len(tail) > places {
		return 0, ErrPrice
	}
	digits := whole + tail + strings.Repeat("0", places-len(tail))
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n > limit {
		return 0, ErrPrice
	}
	if negative {
		n = -n
	}
	return n, nil
}

func (g Group) Price(s string) (int64, error) { return minor(s, g.Places, maxCharge) }

func (g Group) Format(amount int64) string {
	sign := ""
	if amount < 0 {
		sign = "-"
		amount = -amount
	}
	s := strconv.FormatInt(amount, 10)
	if g.Places <= 0 || g.Places > 3 {
		return sign + s
	}
	if len(s) <= g.Places {
		s = strings.Repeat("0", g.Places-len(s)+1) + s
	}
	at := len(s) - g.Places
	return sign + s[:at] + "." + s[at:]
}
