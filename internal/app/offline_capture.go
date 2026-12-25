package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// The profile ID binds drafts to an account incarnation, not just a username.
// It is not a session credential. Sync always uses the current server session.
var (
	offlineEntryID     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	offlineProfileID   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errOfflineAccount  = errors.New("These entries belong to a different account. Sign in to the original account to sync them.")
	errOfflineWallet   = errors.New("This wallet is unavailable or its currency changed. Review the entry before recording it manually.")
	errOfflineConflict = errors.New("This draft ID was already used for a different entry. Review the transaction list before trying again.")
)

type offlineEntry struct {
	Profile     string `json:"profile"`
	ID          string `json:"id"`
	Wallet      int    `json:"wallet"`
	Currency    string `json:"currency"`
	AmountMinor int64  `json:"amount_minor"`
	Type        string `json:"type"`
	Date        string `json:"date"`
	Note        string `json:"note"`
}

func offlineCurrency(s string) string {
	switch key := strings.ToUpper(strings.TrimSpace(s)); key {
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

func (app *App) offlineCaptureRequest(w http.ResponseWriter, r *http.Request, methods ...string) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	allowed := false
	for _, m := range methods {
		allowed = allowed || r.Method == m
	}
	if !allowed {
		w.Header().Set("Allow", strings.Join(methods, ", "))
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return "", false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
			jsonError(w, "offline capture must be used from the Spendly site", http.StatusForbidden)
			return "", false
		}
	}
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "Sign in to Spendly before syncing.", http.StatusUnauthorized)
		return "", false
	}
	if r.Method == http.MethodPost {
		contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if contentType != "application/json" {
			jsonError(w, "expected JSON", http.StatusUnsupportedMediaType)
			return "", false
		}
	}
	return username, true
}

func (app *App) handleOfflineProfile(w http.ResponseWriter, r *http.Request) {
	username, ok := app.offlineCaptureRequest(w, r, http.MethodGet, http.MethodPost)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 256)
		var body struct{}
		if !decodeOfflineJSON(r.Body, &body) {
			jsonError(w, "invalid setup request", http.StatusBadRequest)
			return
		}
		id, err := generateToken()
		if err == nil {
			_, err = app.DB.db.ExecContext(r.Context(), `INSERT INTO offline_capture_profiles(username, profile_id)
				SELECT username, ? FROM users WHERE username = ? ON CONFLICT(username) DO NOTHING`, id, username)
		}
		if err != nil {
			offlineCaptureError(w, err)
			return
		}
	}

	var id string
	err := app.DB.db.QueryRowContext(r.Context(), `SELECT profile_id FROM offline_capture_profiles WHERE username = ?`, username).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		jsonOK(w, map[string]any{"profile": nil})
		return
	}
	if err != nil {
		offlineCaptureError(w, err)
		return
	}
	if err := app.DB.ensureDefaultAccounts(username); err != nil {
		offlineCaptureError(w, err)
		return
	}
	rows, err := app.DB.db.QueryContext(r.Context(), `SELECT id, name, COALESCE(currency, '') FROM accounts WHERE username = ? ORDER BY is_default DESC, id`, username)
	if err != nil {
		offlineCaptureError(w, err)
		return
	}
	defer rows.Close()
	type wallet struct {
		ID       int    `json:"id"`
		Name     string `json:"name"`
		Currency string `json:"currency"`
	}
	wallets := []wallet{}
	for rows.Next() {
		var v wallet
		if err := rows.Scan(&v.ID, &v.Name, &v.Currency); err != nil {
			offlineCaptureError(w, err)
			return
		}
		v.Currency = offlineCurrency(v.Currency)
		wallets = append(wallets, v)
	}
	if err := rows.Err(); err != nil {
		offlineCaptureError(w, err)
		return
	}
	jsonOK(w, map[string]any{"profile": id, "wallets": wallets})
}

func decodeOfflineJSON(body io.Reader, out any) bool {
	d := json.NewDecoder(body)
	d.DisallowUnknownFields()
	return d.Decode(out) == nil && d.Decode(new(any)) == io.EOF
}

func offlineCaptureError(w http.ResponseWriter, err error) {
	log.Printf("offline capture: %v", err)
	jsonError(w, "Could not complete the request. Your draft can be retried safely.", http.StatusInternalServerError)
}

func (app *App) handleOfflineSync(w http.ResponseWriter, r *http.Request) {
	username, ok := app.offlineCaptureRequest(w, r, http.MethodPost)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var entry offlineEntry
	if !decodeOfflineJSON(r.Body, &entry) {
		jsonError(w, "invalid entry", http.StatusBadRequest)
		return
	}
	entry.Note = strings.TrimSpace(entry.Note)
	if strings.TrimSpace(entry.Currency) == "" {
		jsonError(w, "A wallet currency is required.", http.StatusBadRequest)
		return
	}
	entry.Currency = offlineCurrency(entry.Currency)
	amount := float64(entry.AmountMinor) / 100
	date, dateOK := parseFormDate(entry.Date, app.DB.now(username))
	if !offlineProfileID.MatchString(entry.Profile) || !offlineEntryID.MatchString(entry.ID) || entry.Wallet <= 0 || len(entry.Currency) > 16 || !dateOK || entry.Date == "" || len([]rune(entry.Note)) > 240 || validateTransaction(amount, entry.Type) != nil {
		jsonError(w, "Check the entry amount, date and wallet.", http.StatusBadRequest)
		return
	}
	if err := app.DB.postOfflineEntry(r.Context(), username, entry, date); err != nil {
		switch err {
		case errOfflineAccount:
			jsonError(w, err.Error(), http.StatusForbidden)
		case errOfflineWallet, errOfflineConflict:
			jsonError(w, err.Error(), http.StatusConflict)
		default:
			offlineCaptureError(w, err)
		}
		return
	}
	jsonOK(w, map[string]string{"status": "synced", "id": entry.ID})
}

func (s *DBStore) postOfflineEntry(ctx context.Context, username string, entry offlineEntry, date time.Time) error {
	payload, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Reserve the draft ID as the first write, in the same transaction as the
	// ledger insert. Keep the receipt after ledger deletion so a retry cannot
	// bring back a transaction the user already deleted.
	res, err := tx.ExecContext(ctx, `INSERT INTO offline_capture_posts (username, entry_id, digest)
		SELECT username, ?, ? FROM offline_capture_profiles WHERE username = ? AND profile_id = ?
		ON CONFLICT(username, entry_id) DO NOTHING`, entry.ID, digest, username, entry.Profile)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var existing string
		err := tx.QueryRowContext(ctx, `SELECT p.digest FROM offline_capture_posts p
			JOIN offline_capture_profiles f ON f.username = p.username
			WHERE p.username = ? AND p.entry_id = ? AND f.profile_id = ?`, username, entry.ID, entry.Profile).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return errOfflineAccount
		}
		if err != nil {
			return err
		}
		if existing != digest {
			return errOfflineConflict
		}
		return nil
	}
	var currency string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(currency, '') FROM accounts WHERE id = ? AND username = ?`, entry.Wallet, username).Scan(&currency)
	if errors.Is(err, sql.ErrNoRows) {
		return errOfflineWallet
	}
	if err != nil {
		return err
	}
	if offlineCurrency(currency) != entry.Currency {
		return errOfflineWallet
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO transactions (username, amount, category, note, date, type, tags, account_id)
		VALUES (?, ?, 'other', ?, ?, ?, '', ?)`, username, float64(entry.AmountMinor)/100, entry.Note, date, entry.Type, entry.Wallet); err != nil {
		return err
	}
	return tx.Commit()
}
