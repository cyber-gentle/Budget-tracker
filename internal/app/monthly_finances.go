package app

import "time"

// Interpret decoded transaction timestamps in the same calendar as the dashboard.
// This works with existing SQLite rows regardless of their serialized date format.
func monthStart(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
}

type transactionPeriod struct {
	Income, Expense float64
	Spending        map[string]float64
}

func summarizeTransactions(txs []Transaction, from, until time.Time) transactionPeriod {
	p := transactionPeriod{Spending: make(map[string]float64)}
	for _, t := range txs {
		if (!from.IsZero() && t.Date.Before(from)) || (!until.IsZero() && !t.Date.Before(until)) {
			continue
		}
		switch t.Type {
		case "income":
			p.Income += t.Amount
		case "expense":
			p.Expense += t.Amount
			p.Spending[t.Category] += t.Amount
		}
	}
	return p
}

// Legacy unassigned transactions follow GetAccounts: default wallet first,
// otherwise the first wallet. An explicitly missing wallet is not guessed.
func transactionsInCurrency(txs []Transaction, accounts []Account, currency string) []Transaction {
	key := walletCurrencyKey(currency)
	matches := make(map[int]bool, len(accounts)+1)
	matches[0] = len(accounts) == 0 || walletCurrencyKey(accounts[0].Currency) == key
	for _, account := range accounts {
		matches[account.ID] = walletCurrencyKey(account.Currency) == key
	}
	filtered := make([]Transaction, 0, len(txs))
	for _, t := range txs {
		if matches[t.AccountID] {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

func (s *DBStore) profileTransactions(username, currency string, accounts []Account) ([]Transaction, error) {
	txs, err := s.GetTransactions(username)
	if err != nil {
		return nil, err
	}
	return transactionsInCurrency(txs, accounts, currency), nil
}

func (s *DBStore) profileMonth(username, currency string, now time.Time) (transactionPeriod, error) {
	accounts, err := s.GetAccounts(username)
	if err != nil {
		return transactionPeriod{}, err
	}
	txs, err := s.profileTransactions(username, currency, accounts)
	if err != nil {
		return transactionPeriod{}, err
	}
	from := monthStart(now)
	return summarizeTransactions(txs, from, from.AddDate(0, 1, 0)), nil
}

func savingsRateForPeriod(p transactionPeriod) int {
	if p.Income <= 0 {
		return 0
	}
	return max(0, int((p.Income-p.Expense)/p.Income*100))
}
