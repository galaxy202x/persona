package settle

import "slices"

// Payment is an owner-recorded reimbursement. A voided entry remains in
// the numbered history, so a correction never renumbers later receipts.
type Payment struct {
	From   int    `json:"from"`
	To     int    `json:"to"`
	Amount string `json:"amount"`
	Voided bool   `json:"voided,omitempty"`
}

type Balance struct {
	Member   int    `json:"member"`
	Name     string `json:"name"`
	Paid     string `json:"paid"`
	Share    string `json:"share"`
	Sent     string `json:"sent"`
	Received string `json:"received"`
	Net      string `json:"net"`
}

type Account struct {
	Total       string    `json:"total"`
	Balances    []Balance `json:"balances"`
	Suggestions []Payment `json:"suggestions,omitempty"`
	Outstanding string    `json:"outstanding"`
}

type balance struct{ paid, share, sent, received int64 }

func (b balance) net() int64 { return b.paid - b.share + b.sent - b.received }

func (g Group) payment(p Payment) (int64, error) {
	amount, err := minor(p.Amount, g.Places, maxTransfer)
	if err != nil || amount <= 0 || !g.has(p.From) || !g.has(p.To) || p.From == p.To {
		return 0, ErrPayment
	}
	return amount, nil
}

// A positive net is money to receive. Never reject an old payment just
// because expenses have since changed. A canceled booking can legitimately
// reverse who owes whom.
func (g Group) account(charges []Charge, history []Payment) ([]balance, int64, error) {
	if !g.Valid() {
		return nil, 0, ErrGroup
	}
	if len(charges) > MaxEntries || len(history) > MaxPayments {
		return nil, 0, ErrLimit
	}
	totals := make([]balance, len(g.Names))
	var total int64
	for _, c := range charges {
		if !g.has(c.Payer) || len(c.Parts) != len(totals) || c.Price > maxCharge || c.Price < -maxCharge {
			return nil, 0, ErrSplit
		}
		var sum int64
		for i, part := range c.Parts {
			if part < min(0, c.Price) || part > max(0, c.Price) {
				return nil, 0, ErrSplit
			}
			sum += part
			totals[i].share += part
		}
		if sum != c.Price {
			return nil, 0, ErrSplit
		}
		totals[c.Payer-1].paid += c.Price
		total += c.Price
	}
	for _, p := range history {
		n, err := g.payment(p)
		if err != nil {
			return nil, 0, err
		}
		if !p.Voided {
			totals[p.From-1].sent += n
			totals[p.To-1].received += n
		}
	}
	return totals, total, nil
}

func (g Group) Balances(charges []Charge, history []Payment) (Account, error) {
	totals, total, err := g.account(charges, history)
	if err != nil {
		return Account{}, err
	}
	result := Account{Total: g.Format(total)}
	positions := make([]int64, len(totals))
	var due int64
	for i, row := range totals {
		positions[i] = row.net()
		due += max(0, positions[i])
		result.Balances = append(result.Balances, Balance{Member: i + 1, Name: g.Names[i], Paid: g.Format(row.paid),
			Share: g.Format(row.share), Sent: g.Format(row.sent), Received: g.Format(row.received), Net: g.Format(positions[i])})
	}
	result.Outstanding = g.Format(due)
	// Match the largest debtor and creditor first. Each step clears at
	// least one balance, so a complete suggestion takes at most N-1 steps.
	for {
		from, to := 0, 0
		for i, v := range positions {
			if v < positions[from] {
				from = i
			}
			if v > positions[to] {
				to = i
			}
		}
		n := min(-positions[from], positions[to])
		if n <= 0 {
			break
		}
		result.Suggestions = append(result.Suggestions, Payment{From: from + 1, To: to + 1, Amount: g.Format(n)})
		positions[from] += n
		positions[to] -= n
	}
	return result, nil
}

// Record accepts partial payments and alternate routes between a debtor
// and a creditor. It cannot create a new debt or overpay either side.
func (g Group) Record(charges []Charge, history []Payment, p Payment) ([]Payment, error) {
	totals, _, err := g.account(charges, history)
	if err != nil {
		return nil, err
	}
	if len(history) >= MaxPayments {
		return nil, ErrLimit
	}
	n, err := g.payment(p)
	if err != nil || p.Voided || n > -totals[p.From-1].net() || n > totals[p.To-1].net() {
		return nil, ErrPayment
	}
	p.Amount = g.Format(n)
	return append(slices.Clone(history), p), nil
}

func Void(history []Payment, number int) ([]Payment, error) {
	if number < 1 || number > len(history) || history[number-1].Voided {
		return nil, ErrPayment
	}
	next := slices.Clone(history)
	next[number-1].Voided = true
	return next, nil
}
