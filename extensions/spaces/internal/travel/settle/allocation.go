package settle

import (
	"cmp"
	"slices"
	"strings"
)

type Method string

const (
	Equal    Method = "equal"
	Weighted Method = "weighted"
	Fixed    Method = "fixed"
)

type Share struct {
	Member int    `json:"member"`
	Weight int    `json:"weight,omitempty"`
	Amount string `json:"amount,omitempty"`
}

type Rule struct {
	Method Method  `json:"method"`
	Payer  int     `json:"payer"`
	Shares []Share `json:"shares,omitempty"`
}

// Charge holds the signed price and one signed share per roster position.
// A negative price is a refund received by the named payer.
type Charge struct {
	Price int64
	Payer int
	Parts []int64
}

func (g Group) Split(price string, rule Rule) (Charge, error) {
	if !g.Valid() {
		return Charge{}, ErrGroup
	}
	value, err := g.Price(price)
	if err != nil {
		return Charge{}, err
	}
	if !g.has(rule.Payer) || len(rule.Shares) > len(g.Names) {
		return Charge{}, ErrSplit
	}
	shares := rule.Shares
	if rule.Method == Equal && len(shares) == 0 {
		for i := range g.Names {
			shares = append(shares, Share{Member: i + 1})
		}
	}
	if len(shares) == 0 {
		return Charge{}, ErrSplit
	}
	absolute := max(value, -value)
	parts := make([]int64, len(g.Names))
	weights := make([]int64, len(g.Names))
	seen := map[int]bool{}
	var sum int64
	for _, s := range shares {
		if !g.has(s.Member) || seen[s.Member] {
			return Charge{}, ErrSplit
		}
		seen[s.Member] = true
		i := s.Member - 1
		switch rule.Method {
		case Equal:
			if s.Weight != 0 || s.Amount != "" {
				return Charge{}, ErrSplit
			}
			weights[i] = 1
		case Weighted:
			if s.Weight <= 0 || s.Weight > MaxWeight || s.Amount != "" {
				return Charge{}, ErrSplit
			}
			weights[i] = int64(s.Weight)
		case Fixed:
			if s.Weight != 0 || strings.HasPrefix(s.Amount, "-") {
				return Charge{}, ErrSplit
			}
			n, err := g.Price(s.Amount)
			if err != nil {
				return Charge{}, ErrSplit
			}
			parts[i] = n
			sum += n
		default:
			return Charge{}, ErrSplit
		}
	}
	if rule.Method == Fixed {
		if sum != absolute {
			return Charge{}, ErrSplit
		}
	} else {
		parts = proportional(absolute, weights)
	}
	if value < 0 {
		for i := range parts {
			parts[i] = -parts[i]
		}
	}
	return Charge{Price: value, Payer: rule.Payer, Parts: parts}, nil
}

// Largest remainder division conserves the total. Equal remainders go to
// the earlier roster position regardless of request order. The bounded
// product of a charge and one weight always fits int64.
func proportional(value int64, weights []int64) []int64 {
	var total int64
	for _, n := range weights {
		total += n
	}
	parts := make([]int64, len(weights))
	type remainder struct {
		index  int
		amount int64
	}
	var order []remainder
	left := value
	for i, weight := range weights {
		if weight == 0 {
			continue
		}
		product := value * weight
		parts[i] = product / total
		left -= parts[i]
		order = append(order, remainder{i, product % total})
	}
	slices.SortFunc(order, func(a, b remainder) int {
		return cmp.Or(cmp.Compare(b.amount, a.amount), cmp.Compare(a.index, b.index))
	})
	for _, r := range order[:int(left)] {
		parts[r.index]++
	}
	return parts
}
