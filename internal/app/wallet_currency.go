package app

import (
	"sort"
	"strings"
	"time"
)

// walletCurrencyKey treats the app's existing symbol and ISO code spellings as
// the same currency. It does not convert amounts or rewrite saved wallets.
func walletCurrencyKey(currency string) string {
	switch key := strings.ToUpper(strings.TrimSpace(currency)); key {
	case "", "₦", "NGN":
		return "NGN"
	case "$", "USD":
		return "USD"
	case "€", "EUR":
		return "EUR"
	case "£", "GBP":
		return "GBP"
	default:
		return key
	}
}

type walletCurrencyTotal struct {
	Currency string  `json:"currency"`
	Balance  float64 `json:"balance"`
}

func walletTotalsByCurrency(accounts []Account) []walletCurrencyTotal {
	balances := make(map[string]float64)
	for _, account := range accounts {
		balance := account.CurrentBalance
		if account.Type == "credit" {
			balance = -balance
		}
		balances[walletCurrencyKey(account.Currency)] += balance
	}
	totals := make([]walletCurrencyTotal, 0, len(balances))
	for currency, balance := range balances {
		totals = append(totals, walletCurrencyTotal{Currency: currency, Balance: balance})
	}
	sort.Slice(totals, func(i, j int) bool { return totals[i].Currency < totals[j].Currency })
	return totals
}

// walletCurrencyExpenses follows the existing GetAccounts attribution for
// legacy transactions without a wallet: the default wallet, or the first one.
func (s *DBStore) walletCurrencyExpenses(username, currency string, accounts []Account, since time.Time) (float64, error) {
	key := walletCurrencyKey(currency)
	matches := make(map[int]bool, len(accounts)+1)
	for _, account := range accounts {
		matches[account.ID] = walletCurrencyKey(account.Currency) == key
	}
	if len(accounts) > 0 {
		matches[0] = matches[accounts[0].ID] // GetAccounts orders the default first.
	}
	rows, err := s.db.Query(`SELECT COALESCE(account_id, 0), SUM(amount) FROM transactions
		WHERE username = ? AND type = 'expense' AND date >= ? GROUP BY COALESCE(account_id, 0)`, username, since)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var total float64
	for rows.Next() {
		var id int
		var amount float64
		if err := rows.Scan(&id, &amount); err != nil {
			return 0, err
		}
		if matches[id] {
			total += amount
		}
	}
	return total, rows.Err()
}
