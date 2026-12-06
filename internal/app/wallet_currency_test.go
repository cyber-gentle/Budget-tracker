package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMixedCurrencyWalletsStaySeparate(t *testing.T) {
	app := receiptTestApp(t) // Provides authenticated test sessions and a temporary database.
	db := app.DB
	if err := db.Signup("alice", "alice@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	createWallet := func(name, currency string, balance float64) *Account {
		t.Helper()
		wallet, err := db.CreateAccount("alice", name, "bank", currency, "", "", balance, false)
		if err != nil {
			t.Fatal(err)
		}
		return wallet
	}
	naira := createWallet("Naira", "NGN", 10000)
	dollars := createWallet("Dollars", "USD", 100)
	moreDollars := createWallet("More dollars", "$", 25)
	if _, err := db.UpdateAccount(dollars.ID, "alice", "USD wallet", "bank", "", "", "", 100, false); err != nil {
		t.Fatal(err)
	}
	for _, expense := range []struct {
		walletID int
		amount   float64
	}{{naira.ID, 300}, {dollars.ID, 30}} {
		if err := db.AddTransactionFull("alice", expense.amount, "food", "Groceries", "expense", "", expense.walletID); err != nil {
			t.Fatal(err)
		}
	}

	transfer := func(toID int) *httptest.ResponseRecorder {
		body := fmt.Appendf(nil, `{"from_account_id":%d,"to_account_id":%d,"amount":5}`, dollars.ID, toID)
		return receiptRequest(app, http.MethodPost, "/api/accounts/transfer", "alice", "application/json", body)
	}
	if w := transfer(naira.ID); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "cross-currency") {
		t.Fatalf("unexpected cross-currency response: %d %s", w.Code, w.Body)
	}
	if w := transfer(moreDollars.ID); w.Code != http.StatusCreated {
		t.Fatalf("same currency written with a different spelling: %d %s", w.Code, w.Body)
	}
	transfers, err := db.GetAccountTransfers("alice", 10)
	if err != nil || len(transfers) != 1 || transfers[0].ToAccountID != moreDollars.ID {
		t.Fatalf("transfers = %+v, err = %v", transfers, err)
	}

	w := receiptRequest(app, http.MethodGet, "/api/accounts", "alice", "", nil)
	var wallets struct {
		TotalBalance     float64               `json:"total_balance"`
		TotalsByCurrency []walletCurrencyTotal `json:"totals_by_currency"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &wallets); err != nil || w.Code != http.StatusOK {
		t.Fatalf("wallet response: %d %s (decode: %v)", w.Code, w.Body, err)
	}
	want := []walletCurrencyTotal{{Currency: "NGN", Balance: 9700}, {Currency: "USD", Balance: 95}}
	if wallets.TotalBalance != 9700 || !reflect.DeepEqual(wallets.TotalsByCurrency, want) {
		t.Fatalf("wallet totals = %+v, want %+v", wallets, want)
	}

	// Legacy snapshots were not tagged with a currency, so never reuse them.
	now := time.Now()
	lastMonth := time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	if _, err := db.db.Exec(`INSERT INTO net_worth_snapshots (username, date, total_assets, total_liabilities, net_worth)
		VALUES (?, ?, 999999, 0, 999999)`, "alice", lastMonth); err != nil {
		t.Fatal(err)
	}
	worth, err := db.GetNetWorthOverview("alice")
	if err != nil {
		t.Fatal(err)
	}
	if worth.TotalAssets != 9700 || worth.NetWorth != 9700 || !reflect.DeepEqual(worth.WalletTotals, want) {
		t.Fatalf("unexpected net worth: %+v", worth)
	}
	if len(worth.Trend) != 1 || worth.Trend[0].NetWorth != 9700 {
		t.Fatalf("trend should only include known profile-currency values: %+v", worth.Trend)
	}

	forecast, err := db.GenerateCashFlowForecast("alice", WhatIfSimulationParams{})
	if err != nil {
		t.Fatal(err)
	}
	if forecast.Currency != "₦" || forecast.CurrentLiquidCash != 9700 || forecast.HistoricalDailyBurn != 10 {
		t.Fatalf("forecast base or spending included another currency: cash=%v, burn=%v, currency=%q", forecast.CurrentLiquidCash, forecast.HistoricalDailyBurn, forecast.Currency)
	}
	if err := db.SetCurrency("alice", "$"); err != nil {
		t.Fatal(err)
	}
	forecast, err = db.GenerateCashFlowForecast("alice", WhatIfSimulationParams{})
	if err != nil {
		t.Fatal(err)
	}
	if forecast.Currency != "$" || forecast.CurrentLiquidCash != 95 || forecast.HistoricalDailyBurn != 1 {
		t.Fatalf("forecast ignored profile currency selection: cash=%v, burn=%v, currency=%q", forecast.CurrentLiquidCash, forecast.HistoricalDailyBurn, forecast.Currency)
	}
	if err := db.SetCurrency("alice", "£"); err != nil {
		t.Fatal(err)
	}
	forecast, err = db.GenerateCashFlowForecast("alice", WhatIfSimulationParams{})
	if err != nil {
		t.Fatal(err)
	}
	if forecast.CurrentLiquidCash != 0 || forecast.HistoricalDailyBurn != 0 {
		t.Fatalf("forecast found cash or expenses without a wallet in the profile currency: cash=%v, burn=%v", forecast.CurrentLiquidCash, forecast.HistoricalDailyBurn)
	}

}
