package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var errOfflineWalletRevision = errors.New("This wallet changed on another device or has activity that must be moved online. Review the wallet before trying again.")

type offlineWalletDetails struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	Currency     string `json:"currency"`
	OpeningMinor int64  `json:"opening_minor"`
	Color        string `json:"color"`
	Icon         string `json:"icon"`
	Default      bool   `json:"default"`
}

func isWalletOperation(op string) bool {
	return op == "wallet-create" || op == "wallet-update" || op == "wallet-delete"
}

func validWalletReference(id int, ref string) bool {
	return (id > 0 && ref == "") || (id == 0 && offlineEntryID.MatchString(ref))
}

func validOfflineWallet(entry offlineEntry) bool {
	if entry.Operation != "wallet-create" && (entry.Target <= 0 || !offlineProfileID.MatchString(entry.Revision)) {
		return false
	}
	if entry.Operation == "wallet-create" && (entry.Target != 0 || entry.Revision != "") {
		return false
	}
	if entry.Operation == "wallet-delete" {
		return entry.WalletData == nil
	}
	w := entry.WalletData
	if w == nil || strings.TrimSpace(w.Name) == "" || len([]rune(w.Name)) > 100 || !validMoney(float64(w.OpeningMinor)/100) || len(w.Currency) > 16 {
		return false
	}
	switch w.Type {
	case "bank", "mobile_money", "cash", "savings", "credit", "other":
		return true
	}
	return false
}

func lookupOfflineWallet(ctx context.Context, tx *sql.Tx, user, ref string) (int, error) {
	var id int
	err := tx.QueryRowContext(ctx, `SELECT wallet_id FROM offline_ledger_wallet_refs WHERE username=? AND operation_id=?`, user, ref).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errOfflineWallet
	}
	return id, err
}

func applyOfflineWallet(ctx context.Context, tx *sql.Tx, user string, entry offlineEntry) error {
	var old Account
	if entry.Operation != "wallet-create" {
		err := tx.QueryRowContext(ctx, `SELECT id,name,type,COALESCE(currency,''),initial_balance,COALESCE(color,''),COALESCE(icon,''),is_default FROM accounts WHERE username=? AND id=?`, user, entry.Target).Scan(&old.ID, &old.Name, &old.Type, &old.Currency, &old.InitialBalance, &old.Color, &old.Icon, &old.IsDefault)
		if errors.Is(err, sql.ErrNoRows) {
			return errOfflineWalletRevision
		}
		if err != nil {
			return err
		}
		if walletRevision(old) != entry.Revision {
			return errOfflineWalletRevision
		}
	}
	if entry.Operation == "wallet-delete" {
		// Unlike the connected delete flow, never move a wallet's history based on
		// stale data or assume the same destination is still appropriate.
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM transactions WHERE username=? AND account_id=?) + (SELECT COUNT(*) FROM account_transfers WHERE username=? AND (from_account_id=? OR to_account_id=?))`, user, old.ID, user, old.ID, old.ID).Scan(&used); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE username=?`, user).Scan(&count); err != nil {
			return err
		}
		if count <= 1 || old.IsDefault || old.InitialBalance != 0 || used != 0 {
			return errOfflineWalletRevision
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE username=? AND id=?`, user, old.ID)
		return err
	}
	wallet := entry.WalletData
	currency := wallet.Currency
	if entry.Operation == "wallet-update" {
		currency = old.Currency
	} else if currency == "" {
		currency = "₦"
	}
	isDefault := wallet.Default || old.IsDefault
	if isDefault {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET is_default=0 WHERE username=?`, user); err != nil {
			return err
		}
	}
	color, icon := sanitizeColor(wallet.Color), sanitizeIcon(wallet.Icon)
	if color == "" {
		color = "#3B82F6"
	}
	balance := float64(wallet.OpeningMinor) / 100
	if entry.Operation == "wallet-update" {
		_, err := tx.ExecContext(ctx, `UPDATE accounts SET name=?, type=?, currency=?, initial_balance=?, color=?, icon=?, is_default=? WHERE username=? AND id=?`, strings.TrimSpace(wallet.Name), wallet.Type, currency, balance, color, icon, isDefault, user, old.ID)
		return err
	}
	var id int
	if err := tx.QueryRowContext(ctx, `INSERT INTO accounts (username,name,type,currency,initial_balance,color,icon,is_default,created_at) VALUES (?,?,?,?,?,?,?,?,?) RETURNING id`, user, strings.TrimSpace(wallet.Name), wallet.Type, currency, balance, color, icon, isDefault, time.Now()).Scan(&id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO offline_ledger_wallet_refs (username,operation_id,wallet_id) VALUES (?,?,?)`, user, entry.ID, id)
	return err
}
