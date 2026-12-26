package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
)

// Seed only the data used by the normal ledger UI. This is an authenticated
// no-store response; the browser explicitly writes it to its ledger database.
func (app *App) handleOfflineLedger(w http.ResponseWriter, r *http.Request) {
	username, ok := app.offlineCaptureRequest(w, r, http.MethodGet)
	if !ok {
		return
	}
	profile := newCaptured()
	app.handleOfflineProfile(profile, r)
	var binding struct {
		Profile string `json:"profile"`
	}
	if profile.status != http.StatusOK || json.Unmarshal(profile.body.Bytes(), &binding) != nil || !offlineProfileID.MatchString(binding.Profile) {
		jsonError(w, "The device ledger is not ready.", http.StatusConflict)
		return
	}
	data := make(map[string]json.RawMessage)
	for _, path := range []string{"/api/accounts", "/api/transactions", "/api/categories", "/api/tags", "/api/analytics", "/api/budgets/smart"} {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, path, nil)
		if err != nil {
			offlineCaptureError(w, err)
			return
		}
		req.Header = r.Header.Clone()
		req.Host, req.RemoteAddr = r.Host, r.RemoteAddr
		result := newCaptured()
		app.Mux.ServeHTTP(result, req)
		if result.status != http.StatusOK || !json.Valid(result.body.Bytes()) {
			jsonError(w, "Could not load the device ledger.", http.StatusServiceUnavailable)
			return
		}
		if path == "/api/transactions" {
			var rows []Transaction
			if err := json.Unmarshal(result.body.Bytes(), &rows); err != nil {
				offlineCaptureError(w, err)
				return
			}
			type ledgerRow struct {
				Transaction
				Revision string `json:"offline_revision,omitempty"`
			}
			versioned := make([]ledgerRow, 0, len(rows))
			for _, row := range rows {
				revision := ""
				if !row.IsTransfer && row.GoalID == 0 && row.ReceiptURL == "" {
					revision = offlineRevision(row)
				}
				versioned = append(versioned, ledgerRow{row, revision})
			}
			raw, err := json.Marshal(versioned)
			if err != nil {
				offlineCaptureError(w, err)
				return
			}
			data[path] = raw
		} else if path == "/api/accounts" {
			var accounts struct {
				Accounts     []Account `json:"accounts"`
				TotalBalance float64   `json:"total_balance"`
				TotalFmt     string    `json:"total_fmt"`
				Currency     string    `json:"currency"`
			}
			if err := json.Unmarshal(result.body.Bytes(), &accounts); err != nil {
				offlineCaptureError(w, err)
				return
			}
			type walletRow struct {
				Account
				Revision string `json:"offline_revision"`
			}
			rows := make([]walletRow, 0, len(accounts.Accounts))
			for _, wallet := range accounts.Accounts {
				rows = append(rows, walletRow{wallet, walletRevision(wallet)})
			}
			raw, err := json.Marshal(map[string]any{"accounts": rows, "total_balance": accounts.TotalBalance, "total_fmt": accounts.TotalFmt, "currency": accounts.Currency})
			if err != nil {
				offlineCaptureError(w, err)
				return
			}
			data[path] = raw
		} else {
			data[path] = result.body.Bytes()
		}
	}
	refs := map[string]int{}
	rows, err := app.DB.db.QueryContext(r.Context(), `SELECT r.operation_id, r.wallet_id FROM offline_ledger_wallet_refs r JOIN accounts a ON r.wallet_id=a.id AND r.username=a.username WHERE r.username=?`, username)
	if err != nil {
		offlineCaptureError(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var id int
		if err := rows.Scan(&key, &id); err != nil {
			offlineCaptureError(w, err)
			return
		}
		refs[key] = id
	}
	if err := rows.Err(); err != nil {
		offlineCaptureError(w, err)
		return
	}
	now := app.DB.now(username)
	jsonOK(w, map[string]any{"profile": binding.Profile, "data": data, "date": now.Format("2006-01-02"), "wallet_refs": refs})
}

// Compare the last-known record, not merely its ID. Include link fields so a
// concurrently attached receipt or transfer cannot be overwritten offline.
func offlineRevision(t Transaction) string {
	raw, _ := json.Marshal([]any{t.ID, t.Amount, t.Category, t.Note, t.Date.UTC(), t.Type, t.Tags, t.AccountID, t.ReceiptURL, t.IsTransfer, t.GoalID})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func walletRevision(a Account) string {
	raw, _ := json.Marshal([]any{a.ID, a.Name, a.Type, a.Currency, a.InitialBalance, a.Color, a.Icon, a.IsDefault})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
