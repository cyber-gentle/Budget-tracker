package app

import (
	"encoding/json"
	"testing"
)

// The headline balance and the wallet total are the same number, with starting
// balances counted and credit card spending lowering both.
func TestHeadlineBalanceMatchesWallets(t *testing.T) {
	app := receiptTestApp(t)
	if _, err := app.DB.CreateAccount("alice", "Bank", "bank", "₦", "", "", 1000, true); err != nil {
		t.Fatal(err)
	}
	card, err := app.DB.CreateAccount("alice", "Visa", "credit", "₦", "", "", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.DB.AddTransactionFull("alice", 200, "food", "", "expense", "", card.ID); err != nil {
		t.Fatal(err)
	}
	var wallets struct {
		Total float64 `json:"total_balance"`
	}
	var analytics struct {
		Summary struct{ Balance float64 }
	}
	for path, v := range map[string]any{"/api/accounts": &wallets, "/api/analytics": &analytics} {
		w := receiptRequest(app, "GET", path, "alice", "", nil)
		if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	wantMoney(t, "wallet total", wallets.Total, 800)
	wantMoney(t, "headline balance", analytics.Summary.Balance, 800)
}
