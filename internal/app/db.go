package app

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/tursodatabase/libsql-client-go/libsql"
	_ "modernc.org/sqlite"
)

// DBStore wraps the SQL connection to Turso / SQLite.
type DBStore struct {
	db    *sql.DB
	zones sync.Map // username -> *time.Location, see clock.go
}

// resolveDatabase maps the configured database source onto a driver name and
// DSN. Kept pure so driver selection can be unit tested — a bug here picks
// the wrong driver for the DSN and the app cannot start at all.
func resolveDatabase(rawURL, authToken string) (driverName, connStr string) {
	connStr = rawURL
	if connStr == "" {
		connStr = os.Getenv("TURSO_DATABASE_URL")
	}
	if authToken == "" {
		authToken = os.Getenv("TURSO_AUTH_TOKEN")
	}

	driverName = "sqlite"
	switch {
	case connStr == "":
		// Use /tmp in serverless/Vercel environments where root is read-only
		if os.Getenv("VERCEL") != "" || os.Getenv("AWS_LAMBDA_FUNCTION_NAME") != "" {
			connStr = "file:/tmp/spendly.db"
		} else {
			connStr = "file:spendly.db"
		}
	case strings.HasPrefix(connStr, "libsql://") || strings.HasPrefix(connStr, "http://") || strings.HasPrefix(connStr, "https://") || strings.HasPrefix(connStr, "ws://") || strings.HasPrefix(connStr, "wss://"):
		driverName = "libsql"
		if authToken != "" && !strings.Contains(connStr, "authToken=") {
			u, err := url.Parse(connStr)
			if err == nil {
				q := u.Query()
				q.Set("authToken", authToken)
				u.RawQuery = q.Encode()
				connStr = u.String()
			} else {
				connStr = fmt.Sprintf("%s?authToken=%s", connStr, authToken)
			}
		}
	}

	if driverName == "sqlite" && !strings.Contains(connStr, "busy_timeout") {
		// WAL lets readers proceed during writes and busy_timeout makes
		// competing writers wait instead of failing with SQLITE_BUSY. Apply
		// to every local file: connection — not just the built-in default —
		// so an externally supplied file URL gets the same behavior.
		sep := "?"
		if strings.Contains(connStr, "?") {
			sep = "&"
		}
		connStr += sep + "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	}
	return driverName, connStr
}

// NewDBStore connects to Turso (if URL provided) or falls back to local SQLite.
func NewDBStore(rawURL, authToken string) (*DBStore, error) {
	driverName, connStr := resolveDatabase(rawURL, authToken)

	if strings.HasPrefix(connStr, "file:/tmp/spendly.db") {
		log.Print("WARNING: TURSO_DATABASE_URL is not set, so all data is in /tmp and will be lost when this instance stops")
	}

	db, err := sql.Open(driverName, connStr)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	store := &DBStore{db: db}
	if err := store.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migration failed: %w", err)
	}

	return store, nil
}

// Close closes the underlying database connection.
func (s *DBStore) Close() error {
	return s.db.Close()
}

func (s *DBStore) migrate() error {
	schema := `
	CREATE TABLE IF NOT EXISTS users (
		username TEXT PRIMARY KEY,
		full_name TEXT DEFAULT '',
		email TEXT,
		password TEXT NOT NULL,
		currency TEXT DEFAULT '₦',
		created_at DATETIME
	);

	CREATE TABLE IF NOT EXISTS sessions (
		token TEXT PRIMARY KEY,
		username TEXT NOT NULL,
		expires_at DATETIME
	);

	CREATE TABLE IF NOT EXISTS password_resets (
		token_hash TEXT PRIMARY KEY,
		username TEXT NOT NULL,
		expires_at INTEGER NOT NULL
	);

	CREATE TABLE IF NOT EXISTS transactions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		amount REAL NOT NULL,
		category TEXT NOT NULL,
		note TEXT,
		date DATETIME,
		type TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS offline_capture_profiles (
		username TEXT PRIMARY KEY,
		profile_id TEXT NOT NULL UNIQUE
	);

	CREATE TABLE IF NOT EXISTS offline_capture_posts (
		username TEXT NOT NULL,
		entry_id TEXT NOT NULL,
		digest TEXT NOT NULL,
		PRIMARY KEY (username, entry_id)
	);

 CREATE TABLE IF NOT EXISTS offline_ledger_wallet_refs (
  username TEXT NOT NULL,
  operation_id TEXT NOT NULL,
  wallet_id INTEGER NOT NULL,
  PRIMARY KEY (username, operation_id)
 );

	CREATE TABLE IF NOT EXISTS budgets (
		username TEXT NOT NULL,
		category TEXT NOT NULL,
		monthly_limit REAL NOT NULL,
		PRIMARY KEY (username, category)
	);

	CREATE TABLE IF NOT EXISTS debts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		person_name TEXT NOT NULL,
		amount REAL NOT NULL,
		amount_paid REAL NOT NULL DEFAULT 0,
		type TEXT NOT NULL,
		due_date DATETIME,
		note TEXT,
		status TEXT NOT NULL DEFAULT 'unpaid',
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_debts_user ON debts(username);

	CREATE TABLE IF NOT EXISTS subscriptions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		name TEXT NOT NULL,
		amount REAL NOT NULL,
		category TEXT NOT NULL,
		billing_cycle TEXT NOT NULL DEFAULT 'monthly',
		next_due_date DATETIME NOT NULL,
		status TEXT NOT NULL DEFAULT 'active',
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_subscriptions_user ON subscriptions(username);

	CREATE TABLE IF NOT EXISTS goals (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		name TEXT NOT NULL,
		target_amount REAL NOT NULL,
		saved_amount REAL NOT NULL DEFAULT 0,
		category TEXT NOT NULL DEFAULT 'savings',
		target_date DATETIME,
		color TEXT DEFAULT '#10B981',
		emoji TEXT DEFAULT '',
		status TEXT NOT NULL DEFAULT 'in_progress',
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_goals_user ON goals(username);

	CREATE TABLE IF NOT EXISTS goal_contributions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		goal_id INTEGER NOT NULL,
		username TEXT NOT NULL,
		amount REAL NOT NULL,
		type TEXT NOT NULL,
		note TEXT,
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_contributions_goal ON goal_contributions(goal_id);
	CREATE TABLE IF NOT EXISTS categories (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		name TEXT NOT NULL,
		slug TEXT NOT NULL,
		type TEXT NOT NULL,
		color TEXT DEFAULT '#10B981',
		emoji TEXT DEFAULT '',
		is_default BOOLEAN DEFAULT 0,
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_categories_user ON categories(username);

	CREATE TABLE IF NOT EXISTS accounts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		name TEXT NOT NULL,
		type TEXT NOT NULL,
		currency TEXT DEFAULT '₦',
		initial_balance REAL NOT NULL DEFAULT 0,
		color TEXT DEFAULT '#3B82F6',
		icon TEXT DEFAULT '',
		is_default BOOLEAN DEFAULT 0,
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_accounts_user ON accounts(username);

	CREATE TABLE IF NOT EXISTS account_transfers (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		from_account_id INTEGER NOT NULL,
		to_account_id INTEGER NOT NULL,
		amount REAL NOT NULL,
		note TEXT,
		date DATETIME,
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_transfers_user ON account_transfers(username);

	CREATE TABLE IF NOT EXISTS splits (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		title TEXT NOT NULL,
		total_amount REAL NOT NULL,
		payer_name TEXT NOT NULL,
		payer_is_user INTEGER NOT NULL DEFAULT 1,
		category TEXT NOT NULL DEFAULT 'General',
		date DATETIME NOT NULL,
		split_type TEXT NOT NULL DEFAULT 'equal',
		note TEXT,
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_splits_user ON splits(username);

	CREATE TABLE IF NOT EXISTS split_participants (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		split_id INTEGER NOT NULL,
		username TEXT NOT NULL,
		name TEXT NOT NULL,
		share_amount REAL NOT NULL,
		is_user INTEGER NOT NULL DEFAULT 0,
		debt_id INTEGER DEFAULT NULL,
		status TEXT NOT NULL DEFAULT 'pending'
	);
	CREATE INDEX IF NOT EXISTS idx_split_participants ON split_participants(split_id);

	CREATE TABLE IF NOT EXISTS custom_assets_liabilities (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		name TEXT NOT NULL,
		type TEXT NOT NULL,
		category TEXT NOT NULL,
		amount REAL NOT NULL,
		institution TEXT DEFAULT '',
		notes TEXT DEFAULT '',
		updated_at DATETIME,
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_assets_user ON custom_assets_liabilities(username);

	CREATE TABLE IF NOT EXISTS net_worth_snapshots (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		date TEXT NOT NULL,
		total_assets REAL NOT NULL,
		total_liabilities REAL NOT NULL,
		net_worth REAL NOT NULL,
		created_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_snapshots_user ON net_worth_snapshots(username);

	CREATE TABLE IF NOT EXISTS receipts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		file_path TEXT NOT NULL,
		original_filename TEXT NOT NULL,
		merchant TEXT DEFAULT '',
		total_amount REAL DEFAULT 0,
		tax_amount REAL DEFAULT 0,
		tip_amount REAL DEFAULT 0,
		receipt_date DATETIME,
		suggested_category TEXT DEFAULT '',
		raw_ocr_text TEXT DEFAULT '',
		status TEXT DEFAULT 'scanned',
		transaction_id INTEGER DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_receipts_username ON receipts(username);

	CREATE TABLE IF NOT EXISTS rate_limits (
		key TEXT PRIMARY KEY,
		count INTEGER NOT NULL,
		reset_at INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_rate_limits_reset ON rate_limits(reset_at);

	CREATE TABLE IF NOT EXISTS receipt_files (
		file_path TEXT PRIMARY KEY,
		username TEXT NOT NULL,
		data BLOB NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_receipt_files_username ON receipt_files(username);

	CREATE TABLE IF NOT EXISTS recurring_incomes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		name TEXT NOT NULL,
		amount REAL NOT NULL,
		frequency TEXT NOT NULL DEFAULT 'monthly',
		next_pay_date DATETIME NOT NULL,
		category TEXT NOT NULL DEFAULT 'salary',
		status TEXT NOT NULL DEFAULT 'active',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_recurring_incomes_user ON recurring_incomes(username);

	CREATE TABLE IF NOT EXISTS cash_flow_settings (
		username TEXT PRIMARY KEY,
		safety_buffer REAL NOT NULL DEFAULT 1000,
		discretionary_daily_burn REAL NOT NULL DEFAULT 0,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS ai_settings (
		username TEXT PRIMARY KEY,
		provider TEXT DEFAULT 'hybrid',
		api_key TEXT DEFAULT '',
		model TEXT DEFAULT '',
		auto_save INTEGER DEFAULT 0,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	`
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}

	// Migrate existing tables if columns don't exist. Errors are checked:
	// "duplicate column"/"already exists" is the expected idempotent re-run,
	// but anything else (disk full, locked DB, corruption) must abort startup
	// instead of leaving the app running with a missing schema whose queries
	// then fail confusingly at runtime.
	for _, stmt := range []string{
		"ALTER TABLE users ADD COLUMN email TEXT",
		"ALTER TABLE users ADD COLUMN full_name TEXT DEFAULT ''",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email ON users(email)",
		"ALTER TABLE transactions ADD COLUMN tags TEXT DEFAULT ''",
		"ALTER TABLE transactions ADD COLUMN account_id INTEGER DEFAULT 0",
		"ALTER TABLE transactions ADD COLUMN receipt_url TEXT DEFAULT ''",
		"ALTER TABLE transactions ADD COLUMN is_transfer INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE transactions ADD COLUMN goal_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE debts ADD COLUMN split_id INTEGER DEFAULT NULL",
		"ALTER TABLE receipts ADD COLUMN transaction_id INTEGER DEFAULT 0",
		// transactions is the busiest table and almost every query filters by user and sorts by date.
		"CREATE INDEX IF NOT EXISTS idx_transactions_user_date ON transactions(username, date)",
	} {
		if _, err := s.db.Exec(stmt); err != nil && !isSchemaAlreadyApplied(err) {
			return fmt.Errorf("migration %q: %w", stmt, err)
		}
	}

	if err := s.migrateAssistant(); err != nil {
		return err
	}
	if err := s.linkGoalTransactions(); err != nil {
		return fmt.Errorf("link goal transactions: %w", err)
	}

	return nil
}

// isSchemaAlreadyApplied reports whether err is the expected "already there"
// outcome of an idempotent migration statement re-run against a migrated
// database (modernc.org/sqlite wording).
func isSchemaAlreadyApplied(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "duplicate column name") || strings.Contains(msg, "already exists")
}

// ─── Authentication & User Methods ──────────────────────────────────────────

func (s *DBStore) Signup(username, email, password string, optFullName ...string) error {

	username = strings.TrimSpace(username)
	email = strings.ToLower(strings.TrimSpace(email))
	fullName := ""
	if len(optFullName) > 0 {
		fullName = strings.TrimSpace(optFullName[0])
	}
	if username == "" || email == "" || password == "" {
		return fmt.Errorf("username, email, and password are required")
	}
	if len(password) < 6 {
		return fmt.Errorf("password must be at least 6 characters")
	}

	if !strings.Contains(email, "@") || !strings.Contains(email, ".") {
		return fmt.Errorf("please enter a valid email address")
	}

	// Restrict the charset up front: the username ends up in HTTP headers
	// (export filenames) and filesystem paths, where quotes, CRLF or slashes
	// would enable header injection or path escapes.
	if len(username) < 2 || len(username) > 32 || !usernameRe.MatchString(username) {
		return fmt.Errorf("username must be 2-32 characters (letters, numbers, dot, underscore, dash)")
	}

	var exists int
	err := s.db.QueryRow("SELECT COUNT(1) FROM users WHERE LOWER(username) = LOWER(?)", username).Scan(&exists)
	if err != nil {
		return err
	}
	if exists > 0 {
		return fmt.Errorf("username already taken")
	}

	var emailExists int
	err = s.db.QueryRow("SELECT COUNT(1) FROM users WHERE LOWER(email) = LOWER(?)", email).Scan(&emailExists)
	if err != nil {
		return err
	}
	if emailExists > 0 {
		return fmt.Errorf("email address already in use")
	}

	hash, err := createPasswordHash(password)
	if err != nil {
		return err
	}

	_, err = s.db.Exec("INSERT INTO users (username, full_name, email, password, currency, created_at) VALUES (?, ?, ?, ?, '₦', ?)",
		username, fullName, email, hash, time.Now())
	if err != nil {
		// Someone else can take the name or email between the checks above and here.
		if strings.Contains(err.Error(), "users.username") {
			return fmt.Errorf("username already taken")
		}
		if strings.Contains(err.Error(), "users.email") {
			return fmt.Errorf("email address already in use")
		}
		return err
	}
	// Create the starter wallets now rather than racing to create them on first page load.
	return s.ensureDefaultAccounts(username)
}

func (s *DBStore) Login(identifier, password string) (string, error) {

	identifier = strings.TrimSpace(identifier)
	if identifier == "" || password == "" {
		return "", fmt.Errorf("email/username and password are required")
	}

	var username, storedHash string
	err := s.db.QueryRow(
		"SELECT username, password FROM users WHERE LOWER(username) = LOWER(?) OR LOWER(email) = LOWER(?) LIMIT 1",
		identifier, identifier,
	).Scan(&username, &storedHash)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", fmt.Errorf("invalid email/username or password")
		}
		return "", err
	}

	matched, needsUpgrade := verifyPassword(storedHash, password)
	if !matched {
		return "", fmt.Errorf("invalid email/username or password")
	}

	if needsUpgrade {
		if newHash, err := createPasswordHash(password); err == nil {
			_, _ = s.db.Exec("UPDATE users SET password = ? WHERE username = ?", newHash, username)
		}
	}

	token, err := generateToken()
	if err != nil {
		return "", err
	}

	expiresAt := time.Now().Add(7 * 24 * time.Hour)
	_, err = s.db.Exec("INSERT INTO sessions (token, username, expires_at) VALUES (?, ?, ?)", token, username, expiresAt)
	if err != nil {
		return "", err
	}

	return token, nil
}

func (s *DBStore) ValidateSession(token string) (string, bool) {

	if token == "" {
		return "", false
	}

	var username string
	var expiresAt time.Time
	err := s.db.QueryRow("SELECT username, expires_at FROM sessions WHERE token = ?", token).Scan(&username, &expiresAt)
	if err != nil {
		return "", false
	}

	if time.Now().After(expiresAt) {
		go func(t string) {
			_, _ = s.db.Exec("DELETE FROM sessions WHERE token = ?", t)
		}(token)
		return "", false
	}

	return username, true
}

func (s *DBStore) Logout(token string) {
	_, _ = s.db.Exec("DELETE FROM sessions WHERE token = ?", token)
}

// CleanupExpiredSessions deletes every session past its expiry. Sessions
// previously only expired lazily — when their owner happened to make a
// request — so abandoned sessions grew the table unboundedly.
func (s *DBStore) CleanupExpiredSessions() (int64, error) {
	res, err := s.db.Exec("DELETE FROM sessions WHERE expires_at < ?", time.Now())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *DBStore) GetCurrency(username string) string {

	var curr string
	err := s.db.QueryRow("SELECT currency FROM users WHERE username = ?", username).Scan(&curr)
	if err != nil || curr == "" {
		return "₦"
	}
	return curr
}

var errUnknownCurrency = errors.New("unknown currency")

// validCurrency reports whether c is one of the symbols the pages offer.
func validCurrency(c string) bool {
	switch c {
	case "₦", "$", "€", "£", "¥", "₹", "C$", "A$", "₵", "KSh", "R":
		return true
	}
	return false
}

func (s *DBStore) SetCurrency(username, currency string) error {

	if currency == "" {
		currency = "₦"
	}
	_, err := s.db.Exec("UPDATE users SET currency = ? WHERE username = ?", currency, username)
	return err
}

// UserProfile represents public/editable profile information for a user.
type UserProfile struct {
	Username  string `json:"username"`
	FullName  string `json:"full_name"`
	Email     string `json:"email"`
	Currency  string `json:"currency"`
	CreatedAt string `json:"created_at"`
}

func (s *DBStore) GetProfile(username string) (*UserProfile, error) {

	var prof UserProfile
	var createdAt time.Time
	var email, fullName, curr sql.NullString

	err := s.db.QueryRow(
		"SELECT username, full_name, email, currency, created_at FROM users WHERE username = ?",
		username,
	).Scan(&prof.Username, &fullName, &email, &curr, &createdAt)
	if err != nil {
		return nil, err
	}
	if fullName.Valid {
		prof.FullName = fullName.String
	}
	if email.Valid {
		prof.Email = email.String
	}
	if curr.Valid && curr.String != "" {
		prof.Currency = curr.String
	} else {
		prof.Currency = "₦"
	}
	prof.CreatedAt = createdAt.Format(time.RFC3339)
	return &prof, nil
}

func (s *DBStore) UpdateProfile(username, fullName, email, currency, currentPass, newPass string) error {

	fullName = strings.TrimSpace(fullName)
	email = strings.ToLower(strings.TrimSpace(email))
	currency = strings.TrimSpace(currency)

	if email != "" {
		if !strings.Contains(email, "@") || !strings.Contains(email, ".") {
			return fmt.Errorf("please enter a valid email address")
		}
		var emailExists int
		err := s.db.QueryRow("SELECT COUNT(1) FROM users WHERE LOWER(email) = LOWER(?) AND username != ?", email, username).Scan(&emailExists)
		if err != nil {
			return err
		}
		if emailExists > 0 {
			return fmt.Errorf("email address already in use by another account")
		}
	}

	if currency == "" {
		currency = s.GetCurrency(username) // not sent: keep the current one
	} else if !validCurrency(currency) {
		return errUnknownCurrency
	}

	if newPass != "" {
		if len(newPass) < 6 {
			return fmt.Errorf("new password must be at least 6 characters")
		}
		if currentPass == "" {
			return fmt.Errorf("current password is required to set a new password")
		}

		var storedHash string
		err := s.db.QueryRow("SELECT password FROM users WHERE username = ?", username).Scan(&storedHash)
		if err != nil {
			return err
		}

		matched, _ := verifyPassword(storedHash, currentPass)
		if !matched {
			return fmt.Errorf("current password is incorrect")
		}

		newHash, err := createPasswordHash(newPass)
		if err != nil {
			return err
		}

		_, err = s.db.Exec("UPDATE users SET full_name = ?, email = ?, currency = ?, password = ? WHERE username = ?",
			fullName, email, currency, newHash, username)
		if err != nil {
			return err
		}
		// A password change must sign out every existing session, including stolen ones.
		_, err = s.db.Exec("DELETE FROM sessions WHERE username = ?", username)
		return err
	}

	_, err := s.db.Exec("UPDATE users SET full_name = ?, email = ?, currency = ? WHERE username = ?",
		fullName, email, currency, username)
	return err
}

var hexColorRe = regexp.MustCompile(`^#[0-9A-Fa-f]{3,8}$`)

// usernameRe restricts usernames to a header- and path-safe charset
// (validated at signup).
var usernameRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

// sanitizeColor accepts only hex colors: the frontend interpolates colors into
// style attributes, so anything else could break out of the attribute.
func sanitizeColor(c string) string {
	c = strings.TrimSpace(c)
	if !hexColorRe.MatchString(c) {
		return ""
	}
	return c
}

// sanitizeIcon keeps emoji/icon values short and free of markup characters,
// since the frontend renders them unescaped into HTML.
func sanitizeIcon(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune("<>\"'&`\\", r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 16 {
		s = string(r[:16])
	}
	return s
}

// ─── Transaction Methods ───────────────────────────────────────────────────

func parseTags(tags string) (string, []string) {
	tags = strings.TrimSpace(tags)
	if tags == "" {
		return "", []string{}
	}
	parts := strings.FieldsFunc(tags, func(r rune) bool {
		return r == ',' || r == ';'
	})
	var cleaned []string
	seen := make(map[string]bool)
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.TrimPrefix(p, "#")
		p = strings.ToLower(p)
		if p != "" && !seen[p] {
			seen[p] = true
			cleaned = append(cleaned, p)
		}
	}
	return strings.Join(cleaned, ","), cleaned
}

// validateTransaction guards every user-driven transaction write: a non-finite amount
// would make the user's transaction list unencodable as JSON.
func validateTransaction(amount float64, txnType string) error {
	if !validMoney(amount) || amount <= 0 {
		return errInvalidMoney
	}
	if txnType != "income" && txnType != "expense" {
		return fmt.Errorf("type must be income or expense")
	}
	return nil
}

// checkAccountOwnership rejects account IDs that don't belong to the user:
// without this, a caller can attach transactions to another user's account,
// polluting the per-account report joins. 0 means "no account".
func (s *DBStore) checkAccountOwnership(username string, accountID int) error {
	if accountID <= 0 {
		return nil
	}
	var one int
	err := s.db.QueryRow("SELECT 1 FROM accounts WHERE id = ? AND username = ?", accountID, username).Scan(&one)
	if err == sql.ErrNoRows {
		return fmt.Errorf("unknown account")
	}
	return err
}

// validPositiveMoney rejects NaN/Inf as well as non-positive amounts: NaN
// slips past `x <= 0` checks (NaN <= 0 is false) and would poison SUM
// aggregates and JSON encoding downstream.
func validPositiveMoney(v float64) bool {
	return validMoney(v) && v > 0
}

func (s *DBStore) AddTransactionFull(username string, amount float64, category, note, txnType, tags string, accountID int, optDate ...time.Time) error {
	if err := validateTransaction(amount, txnType); err != nil {
		return err
	}
	if err := s.checkAccountOwnership(username, accountID); err != nil {
		return err
	}

	txDate := s.now(username)
	if len(optDate) > 0 && !optDate[0].IsZero() {
		txDate = optDate[0]
	}

	cleanTags, _ := parseTags(tags)

	_, err := s.db.Exec(
		"INSERT INTO transactions (username, amount, category, note, date, type, tags, account_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		username, amount, category, note, txDate, txnType, cleanTags, accountID,
	)
	return err
}

func (s *DBStore) AddTransactionWithTags(username string, amount float64, category, note, txnType, tags string, optDate ...time.Time) error {
	return s.AddTransactionFull(username, amount, category, note, txnType, tags, 0, optDate...)
}

func (s *DBStore) AddTransaction(username string, amount float64, category, note, txnType string, optDate ...time.Time) error {
	return s.AddTransactionFull(username, amount, category, note, txnType, "", 0, optDate...)
}

func (s *DBStore) AddTransactionWithReceipt(username string, amount float64, category, note, txnType, tags string, accountID int, receiptURL string, optDate ...time.Time) (int, error) {
	if err := validateTransaction(amount, txnType); err != nil {
		return 0, err
	}
	if err := s.checkAccountOwnership(username, accountID); err != nil {
		return 0, err
	}

	txDate := s.now(username)
	if len(optDate) > 0 && !optDate[0].IsZero() {
		txDate = optDate[0]
	}

	cleanTags, _ := parseTags(tags)

	res, err := s.db.Exec(
		"INSERT INTO transactions (username, amount, category, note, date, type, tags, account_id, receipt_url) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		username, amount, category, note, txDate, txnType, cleanTags, accountID, receiptURL,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return int(id), err
}

func (s *DBStore) AttachReceiptToTransaction(id int, username string, receiptURL string) error {

	_, err := s.db.Exec("UPDATE transactions SET receipt_url = ? WHERE id = ? AND username = ?", receiptURL, id, username)
	return err
}

func (s *DBStore) UpdateTransactionFull(id int, username string, amount float64, category, note, txnType, tags string, accountID int, optDate ...time.Time) (bool, error) {
	if err := validateTransaction(amount, txnType); err != nil {
		return false, err
	}
	if err := s.checkAccountOwnership(username, accountID); err != nil {
		return false, err
	}

	cleanTags, _ := parseTags(tags)

	var res sql.Result
	var err error

	if len(optDate) > 0 && !optDate[0].IsZero() {
		res, err = s.db.Exec(
			"UPDATE transactions SET amount = ?, category = ?, note = ?, type = ?, tags = ?, account_id = ?, date = ? WHERE id = ? AND username = ?",
			amount, category, note, txnType, cleanTags, accountID, optDate[0], id, username,
		)
	} else {
		res, err = s.db.Exec(
			"UPDATE transactions SET amount = ?, category = ?, note = ?, type = ?, tags = ?, account_id = ? WHERE id = ? AND username = ?",
			amount, category, note, txnType, cleanTags, accountID, id, username,
		)
	}

	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

func (s *DBStore) UpdateTransactionWithTags(id int, username string, amount float64, category, note, txnType, tags string, optDate ...time.Time) (bool, error) {
	return s.UpdateTransactionFull(id, username, amount, category, note, txnType, tags, 0, optDate...)
}

func (s *DBStore) UpdateTransaction(id int, username string, amount float64, category, note, txnType string, optDate ...time.Time) (bool, error) {
	return s.UpdateTransactionFull(id, username, amount, category, note, txnType, "", 0, optDate...)
}

func (s *DBStore) DeleteTransaction(id int, username string) (bool, error) {

	res, err := s.db.Exec("DELETE FROM transactions WHERE id = ? AND username = ?", id, username)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

func (s *DBStore) GetTransactions(username string) ([]Transaction, error) {

	rows, err := s.db.Query(
		`SELECT t.id, t.amount, t.category, t.note, t.date, t.type, COALESCE(t.tags, ''),
                COALESCE(t.account_id, 0), COALESCE(a.name, ''), COALESCE(a.icon, ''),
                COALESCE(t.receipt_url, ''), t.is_transfer, t.goal_id
         FROM transactions t
         LEFT JOIN accounts a ON a.id = t.account_id AND a.username = t.username
         WHERE t.username = ?
         ORDER BY t.date DESC, t.id DESC`,
		username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var txs []Transaction
	for rows.Next() {
		var t Transaction
		var rawTags string
		if err := rows.Scan(&t.ID, &t.Amount, &t.Category, &t.Note, &t.Date, &t.Type, &rawTags, &t.AccountID, &t.AccountName, &t.AccountIcon, &t.ReceiptURL, &t.IsTransfer, &t.GoalID); err != nil {
			log.Printf("scan error: %v", err)
			continue
		}
		t.Tags = rawTags
		if rawTags != "" {
			_, t.TagList = parseTags(rawTags)
		} else {
			t.TagList = []string{}
		}
		txs = append(txs, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if txs == nil {
		txs = []Transaction{}
	}
	return txs, nil
}

func (s *DBStore) GetPopularTags(username string) ([]string, error) {

	rows, err := s.db.Query("SELECT tags FROM transactions WHERE username = ? AND tags != ''", username)
	if err != nil {
		return []string{}, err
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err == nil {
			_, list := parseTags(raw)
			for _, tag := range list {
				counts[tag]++
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}

	type tagCount struct {
		tag   string
		count int
	}
	var sorted []tagCount
	for k, v := range counts {
		sorted = append(sorted, tagCount{k, v})
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].count > sorted[j].count
	})

	var result []string
	for _, tc := range sorted {
		result = append(result, tc.tag)
	}
	if result == nil {
		result = []string{}
	}
	return result, nil
}

// ─── Budget Methods ────────────────────────────────────────────────────────

func (s *DBStore) GetBudgets(username string) (map[string]float64, error) {

	rows, err := s.db.Query("SELECT category, monthly_limit FROM budgets WHERE username = ?", username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	budgets := make(map[string]float64)
	for rows.Next() {
		var cat string
		var limit float64
		if err := rows.Scan(&cat, &limit); err == nil {
			budgets[cat] = limit
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	return budgets, nil
}

func (s *DBStore) SetBudget(username, category string, limit float64) error {

	if math.IsNaN(limit) || math.IsInf(limit, 0) {
		return fmt.Errorf("invalid budget limit")
	}
	if limit <= 0 {
		_, err := s.db.Exec("DELETE FROM budgets WHERE username = ? AND category = ?", username, category)
		return err
	}

	_, err := s.db.Exec(`
		INSERT INTO budgets (username, category, monthly_limit) VALUES (?, ?, ?)
		ON CONFLICT(username, category) DO UPDATE SET monthly_limit = excluded.monthly_limit
	`, username, category, limit)
	return err
}

// ─── Financial Calculations & Analytics ────────────────────────────────────

// CalculateTotals returns all-time income and spending, which leave out
// transfers, and the balance across all wallets, which includes transfers and
// starting balances.
func (s *DBStore) CalculateTotals(username string) (income, expense, balance float64, err error) {

	rows, err := s.db.Query("SELECT type, is_transfer, COALESCE(SUM(amount), 0) FROM transactions WHERE username = ? GROUP BY type, is_transfer", username)
	if err != nil {
		return 0, 0, 0, err
	}
	defer rows.Close()

	for rows.Next() {
		var t string
		var isTransfer bool
		var total float64
		if err := rows.Scan(&t, &isTransfer, &total); err != nil {
			return 0, 0, 0, err
		}
		switch t {
		case "income":
			balance += total
			if !isTransfer {
				income += total
			}
		case "expense":
			balance -= total
			if !isTransfer {
				expense += total
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, 0, err
	}

	var starting float64
	if err := s.db.QueryRow("SELECT COALESCE(SUM(initial_balance), 0) FROM accounts WHERE username = ?", username).Scan(&starting); err != nil {
		return 0, 0, 0, err
	}
	return income, expense, balance + starting, nil
}

// GetCurrentMonthSpending returns this month's spending per category. It filters
// dates in Go: comparing them as text in SQL dropped the 1st of the month and
// let in the 1st of the next, because the stored and compared formats differ.
func (s *DBStore) GetCurrentMonthSpending(username string) (map[string]float64, error) {
	return s.CategoryBreakdown(username, false)
}

func (s *DBStore) GetTrendsByTimeFrame(username, timeframe, startDateStr, endDateStr string) ([]MonthlySummary, error) {
	txs, err := s.GetTransactions(username)
	if err != nil {
		return nil, err
	}
	return calculateTrendsAt(s.now(username), withoutTransfers(txs), timeframe, startDateStr, endDateStr), nil
}

func (s *DBStore) GetMonthlyTrends(username string, monthsBack int) ([]MonthlySummary, error) {
	if monthsBack <= 0 {
		monthsBack = 6
	}
	return s.GetTrendsByTimeFrame(username, fmt.Sprintf("%dm", monthsBack), "", "")
}

func (s *DBStore) CategoryBreakdown(username string, allTime bool) (map[string]float64, error) {
	txs, err := s.GetTransactions(username)
	if err != nil {
		return nil, err
	}

	now := s.now(username)
	res := make(map[string]float64)
	for _, t := range txs {
		if t.Type != "expense" || t.IsTransfer {
			continue
		}
		if allTime || (t.Date.Year() == now.Year() && t.Date.Month() == now.Month()) {
			res[t.Category] += t.Amount
		}
	}
	return res, nil
}

// ─── Financial Reports & Advanced Analytics ─────────────────────────────────

type ReportKPIs struct {
	TotalIncome           float64 `json:"total_income"`
	TotalExpense          float64 `json:"total_expense"`
	NetSavings            float64 `json:"net_savings"`
	SavingsRate           int     `json:"savings_rate"`
	DailyAvgSpend         float64 `json:"daily_avg_spend"`
	DailyAvgIncome        float64 `json:"daily_avg_income"`
	TransactionCount      int     `json:"transaction_count"`
	IncomeCount           int     `json:"income_count"`
	ExpenseCount          int     `json:"expense_count"`
	LargestExpenseAmount  float64 `json:"largest_expense_amount"`
	LargestExpenseNote    string  `json:"largest_expense_note"`
	LargestExpenseDate    string  `json:"largest_expense_date"`
	TopCategoryName       string  `json:"top_category_name"`
	TopCategoryIcon       string  `json:"top_category_icon"`
	TopCategoryAmount     float64 `json:"top_category_amount"`
	EmergencyRunwayMonths float64 `json:"emergency_runway_months"`
}

type ReportTimelinePoint struct {
	PeriodKey     string  `json:"period_key"`
	Label         string  `json:"label"`
	Income        float64 `json:"income"`
	Expense       float64 `json:"expense"`
	Net           float64 `json:"net"`
	CumulativeNet float64 `json:"cumulative_net"`
}

type ReportCategoryItem struct {
	Category   string  `json:"category"`
	Name       string  `json:"name"`
	Icon       string  `json:"icon"`
	Color      string  `json:"color"`
	Amount     float64 `json:"amount"`
	Percentage int     `json:"percentage"`
	Count      int     `json:"count"`
	Type       string  `json:"type"`
}

type ReportTagItem struct {
	Tag        string  `json:"tag"`
	Amount     float64 `json:"amount"`
	Count      int     `json:"count"`
	Percentage int     `json:"percentage"`
}

type ReportAccountItem struct {
	AccountID   int     `json:"account_id"`
	AccountName string  `json:"account_name"`
	Icon        string  `json:"icon"`
	Color       string  `json:"color"`
	Income      float64 `json:"income"`
	Expense     float64 `json:"expense"`
	Net         float64 `json:"net"`
	Percentage  int     `json:"percentage"`
}

type FinancialReport struct {
	Timeframe           string                `json:"timeframe"`
	TimeframeLabel      string                `json:"timeframe_label"`
	StartDate           string                `json:"start_date"`
	EndDate             string                `json:"end_date"`
	DaysInPeriod        int                   `json:"days_in_period"`
	AccountID           int                   `json:"account_id"`
	CategoryFilter      string                `json:"category_filter"`
	Currency            string                `json:"currency"`
	KPIs                ReportKPIs            `json:"kpis"`
	Timeline            []ReportTimelinePoint `json:"timeline"`
	ExpenseCategories   []ReportCategoryItem  `json:"expense_categories"`
	IncomeCategories    []ReportCategoryItem  `json:"income_categories"`
	TagsAnalytics       []ReportTagItem       `json:"tags_analytics"`
	AccountDistribution []ReportAccountItem   `json:"account_distribution"`
	Transactions        []Transaction         `json:"transactions"`
}

func (s *DBStore) GetDetailedFinancialReport(username, timeframe, startDateStr, endDateStr string, accountID int, categoryFilter string) (*FinancialReport, error) {
	txs, err := s.GetTransactions(username)
	if err != nil {
		return nil, err
	}

	now := s.now(username)
	var start, end time.Time
	timeframeLabel := "This Month"

	timeframe = strings.ToLower(strings.TrimSpace(timeframe))
	if timeframe == "" {
		timeframe = "this_month"
	}

	switch timeframe {
	case "this_month":
		start = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		end = start.AddDate(0, 1, 0).Add(-time.Nanosecond)
		timeframeLabel = now.Format("January 2006")

	case "last_month":
		firstCurrent := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		start = firstCurrent.AddDate(0, -1, 0)
		end = firstCurrent.Add(-time.Nanosecond)
		timeframeLabel = start.Format("January 2006")

	case "3m", "quarter":
		start = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -2, 0)
		end = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 1, 0).Add(-time.Nanosecond)
		timeframeLabel = "Last 3 Months"

	case "6m":
		start = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -5, 0)
		end = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 1, 0).Add(-time.Nanosecond)
		timeframeLabel = "Last 6 Months"

	case "30d":
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		start = today.AddDate(0, 0, -29)
		end = today.AddDate(0, 0, 1).Add(-time.Nanosecond)
		timeframeLabel = "Last 30 Days"

	case "ytd", "this_year":
		start = time.Date(now.Year(), 1, 1, 0, 0, 0, 0, now.Location())
		end = time.Date(now.Year(), 12, 31, 23, 59, 59, 999999999, now.Location())
		timeframeLabel = fmt.Sprintf("YTD %d", now.Year())

	case "1y", "12m":
		start = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(-1, 1, 0)
		end = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 1, 0).Add(-time.Nanosecond)
		timeframeLabel = "Last 12 Months"

	case "all", "all_time":
		// From the first month with a transaction to this month (or later, if
		// something is dated ahead), so averages and charts cover real history.
		start = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		end = start.AddDate(0, 1, 0).Add(-time.Nanosecond)
		for _, t := range txs {
			if t.Date.Before(start) {
				start = time.Date(t.Date.Year(), t.Date.Month(), 1, 0, 0, 0, 0, t.Date.Location())
			}
			if t.Date.After(end) {
				end = time.Date(t.Date.Year(), t.Date.Month(), 1, 0, 0, 0, 0, t.Date.Location()).AddDate(0, 1, 0).Add(-time.Nanosecond)
			}
		}
		timeframeLabel = "All Time"

	case "custom":
		timeframeLabel = "Custom Range"
		if startDateStr != "" {
			if t, err := time.ParseInLocation("2006-01-02", startDateStr, now.Location()); err == nil {
				start = t
			}
		}
		if endDateStr != "" {
			if t, err := time.Parse("2006-01-02", endDateStr); err == nil {
				end = time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 999999999, now.Location())
			}
		}
		if start.IsZero() {
			start = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		}
		if end.IsZero() {
			end = s.now(username)
		}
		if start.After(end) {
			start, end = end, start
		}

	default:
		start = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		end = start.AddDate(0, 1, 0).Add(-time.Nanosecond)
		timeframeLabel = now.Format("January 2006")
	}

	days := calendarDays(start, end)
	if days < 1 {
		days = 1
	}

	// Averages cover only the days that have happened, and what was spent on them.
	today := time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, 999999999, now.Location())
	avgDays, avgEnd := days, end
	if end.After(today) && !start.After(today) {
		avgDays, avgEnd = calendarDays(start, today), today
	}

	// Lookup accounts for mapping and liquid balance
	accounts, _ := s.GetAccounts(username)
	var defaultAccID int
	var totalLiquidBalance float64
	for _, a := range accounts {
		totalLiquidBalance += a.CurrentBalance
		if a.IsDefault {
			defaultAccID = a.ID
		}
	}
	if defaultAccID == 0 && len(accounts) > 0 {
		defaultAccID = accounts[0].ID
	}

	var filtered []Transaction
	categoryFilter = strings.ToLower(strings.TrimSpace(categoryFilter))

	for _, t := range txs {
		if t.Date.Before(start) || t.Date.After(end) {
			continue
		}
		effAccID := t.AccountID
		if effAccID == 0 {
			effAccID = defaultAccID
		}
		if accountID > 0 && effAccID != accountID {
			continue
		}
		if categoryFilter != "" && categoryFilter != "all" && strings.ToLower(t.Category) != categoryFilter {
			continue
		}
		filtered = append(filtered, t)
	}

	var totalIncome, totalExpense float64
	var incomeCount, expenseCount int
	var largestExpenseAmount float64
	var largestExpenseNote, largestExpenseDate string

	expCatMap := make(map[string]float64)
	expCatCount := make(map[string]int)
	incCatMap := make(map[string]float64)
	incCatCount := make(map[string]int)
	tagMap := make(map[string]float64)
	tagCount := make(map[string]int)
	accIncomeMap := make(map[int]float64)
	accExpenseMap := make(map[int]float64)

	// The transaction list keeps transfers; every total below leaves them out.
	cashFlow := withoutTransfers(filtered)

	for _, t := range cashFlow {
		effAccID := t.AccountID
		if effAccID == 0 {
			effAccID = defaultAccID
		}

		if t.Type == "income" {
			totalIncome += t.Amount
			incomeCount++
			incCatMap[t.Category] += t.Amount
			incCatCount[t.Category]++
			accIncomeMap[effAccID] += t.Amount
		} else {
			totalExpense += t.Amount
			expenseCount++
			expCatMap[t.Category] += t.Amount
			expCatCount[t.Category]++
			accExpenseMap[effAccID] += t.Amount

			if t.Amount > largestExpenseAmount {
				largestExpenseAmount = t.Amount
				largestExpenseNote = t.Note
				if largestExpenseNote == "" {
					largestExpenseNote = t.Category
				}
				largestExpenseDate = t.Date.Format("Jan 02, 2006")
			}

			for _, tg := range t.TagList {
				cleanTag := strings.TrimPrefix(strings.TrimSpace(tg), "#")
				if cleanTag != "" {
					tagMap[cleanTag] += t.Amount
					tagCount[cleanTag]++
				}
			}
		}
	}

	netSavings := totalIncome - totalExpense
	savingsRate := 0
	if totalIncome > 0 {
		rate := int(((totalIncome - totalExpense) / totalIncome) * 100)
		if rate > 0 {
			savingsRate = rate
		}
	}
	var spentSoFar, earnedSoFar float64
	for _, t := range cashFlow {
		if t.Date.After(avgEnd) {
			continue
		}
		if t.Type == "income" {
			earnedSoFar += t.Amount
		} else {
			spentSoFar += t.Amount
		}
	}
	dailyAvgSpend := spentSoFar / float64(avgDays)
	dailyAvgIncome := earnedSoFar / float64(avgDays)

	// Runway calculation
	var emergencyRunway float64
	monthlyBurn := dailyAvgSpend * 30.0
	if monthlyBurn > 0 && totalLiquidBalance > 0 {
		runway := totalLiquidBalance / monthlyBurn
		emergencyRunway = math.Round(runway*10) / 10
	}

	// Lookup categories metadata
	categories, _ := s.GetCategories(username)
	categoryMeta := make(map[string]Category)
	for _, c := range categories {
		k := c.Slug
		if k == "" {
			k = c.Key
		}
		categoryMeta[k] = c
		categoryMeta[c.Name] = c
	}

	// Expense Categories List
	var expenseCategories []ReportCategoryItem
	var topCatName, topCatIcon string
	var topCatAmount float64

	for catKey, amt := range expCatMap {
		name := catKey
		icon := ""
		color := "#64748B"
		if meta, ok := categoryMeta[catKey]; ok {
			name = meta.Name
			icon = meta.Icon
			if icon == "" {
				icon = meta.Emoji
			}
			color = meta.Color
		}
		pct := 0
		if totalExpense > 0 {
			pct = int(math.Round((amt / totalExpense) * 100))
		}
		expenseCategories = append(expenseCategories, ReportCategoryItem{
			Category:   catKey,
			Name:       name,
			Icon:       icon,
			Color:      color,
			Amount:     amt,
			Percentage: pct,
			Count:      expCatCount[catKey],
			Type:       "expense",
		})
	}
	sort.Slice(expenseCategories, func(i, j int) bool {
		return expenseCategories[i].Amount > expenseCategories[j].Amount
	})
	if len(expenseCategories) > 0 {
		topCatName = expenseCategories[0].Name
		topCatIcon = expenseCategories[0].Icon
		topCatAmount = expenseCategories[0].Amount
	}

	// Income Categories List
	var incomeCategories []ReportCategoryItem
	for catKey, amt := range incCatMap {
		name := catKey
		icon := ""
		color := "#10B981"
		if meta, ok := categoryMeta[catKey]; ok {
			name = meta.Name
			icon = meta.Icon
			if icon == "" {
				icon = meta.Emoji
			}
			color = meta.Color
		}
		pct := 0
		if totalIncome > 0 {
			pct = int(math.Round((amt / totalIncome) * 100))
		}
		incomeCategories = append(incomeCategories, ReportCategoryItem{
			Category:   catKey,
			Name:       name,
			Icon:       icon,
			Color:      color,
			Amount:     amt,
			Percentage: pct,
			Count:      incCatCount[catKey],
			Type:       "income",
		})
	}
	sort.Slice(incomeCategories, func(i, j int) bool {
		return incomeCategories[i].Amount > incomeCategories[j].Amount
	})

	// Tag Analytics
	var tagsAnalytics []ReportTagItem
	for tg, amt := range tagMap {
		pct := 0
		if totalExpense > 0 {
			pct = int(math.Round((amt / totalExpense) * 100))
		}
		tagsAnalytics = append(tagsAnalytics, ReportTagItem{
			Tag:        tg,
			Amount:     amt,
			Count:      tagCount[tg],
			Percentage: pct,
		})
	}
	sort.Slice(tagsAnalytics, func(i, j int) bool {
		return tagsAnalytics[i].Amount > tagsAnalytics[j].Amount
	})
	if len(tagsAnalytics) > 12 {
		tagsAnalytics = tagsAnalytics[:12]
	}

	// Account Distribution
	var accountDistribution []ReportAccountItem
	for _, a := range accounts {
		exp := accExpenseMap[a.ID]
		inc := accIncomeMap[a.ID]
		if exp == 0 && inc == 0 {
			continue
		}
		pct := 0
		if totalExpense > 0 {
			pct = int(math.Round((exp / totalExpense) * 100))
		}
		accountDistribution = append(accountDistribution, ReportAccountItem{
			AccountID:   a.ID,
			AccountName: a.Name,
			Icon:        a.Icon,
			Color:       a.Color,
			Income:      inc,
			Expense:     exp,
			Net:         inc - exp,
			Percentage:  pct,
		})
	}
	sort.Slice(accountDistribution, func(i, j int) bool {
		return accountDistribution[i].Expense > accountDistribution[j].Expense
	})

	// Timeline construction
	var timeline []ReportTimelinePoint
	var cumNet float64

	if days <= 35 && timeframe != "all" {
		// Daily Timeline
		dayTotals := make(map[string]*ReportTimelinePoint)
		var orderedKeys []string

		cur := start
		for !cur.After(end) {
			k := cur.Format("2006-01-02")
			lbl := cur.Format("Jan 02")
			dayTotals[k] = &ReportTimelinePoint{
				PeriodKey: k,
				Label:     lbl,
			}
			orderedKeys = append(orderedKeys, k)
			cur = cur.AddDate(0, 0, 1)
		}

		for _, t := range cashFlow {
			k := t.Date.Format("2006-01-02")
			if pt, ok := dayTotals[k]; ok {
				if t.Type == "income" {
					pt.Income += t.Amount
				} else {
					pt.Expense += t.Amount
				}
			}
		}

		for _, k := range orderedKeys {
			pt := dayTotals[k]
			pt.Net = pt.Income - pt.Expense
			cumNet += pt.Net
			pt.CumulativeNet = cumNet
			timeline = append(timeline, *pt)
		}
	} else {
		// Monthly Timeline
		monthTotals := make(map[string]*ReportTimelinePoint)
		var orderedKeys []string

		// Same zone for both: start and end can carry different ones, which
		// would drop the last month.
		cur := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
		lastMonth := time.Date(end.Year(), end.Month(), 1, 0, 0, 0, 0, time.UTC)

		for !cur.After(lastMonth) {
			k := cur.Format("2006-01")
			lbl := cur.Format("Jan 2006")
			monthTotals[k] = &ReportTimelinePoint{
				PeriodKey: k,
				Label:     lbl,
			}
			orderedKeys = append(orderedKeys, k)
			cur = cur.AddDate(0, 1, 0)
		}

		for _, t := range cashFlow {
			k := t.Date.Format("2006-01")
			if pt, ok := monthTotals[k]; ok {
				if t.Type == "income" {
					pt.Income += t.Amount
				} else {
					pt.Expense += t.Amount
				}
			}
		}

		for _, k := range orderedKeys {
			pt := monthTotals[k]
			pt.Net = pt.Income - pt.Expense
			cumNet += pt.Net
			pt.CumulativeNet = cumNet
			timeline = append(timeline, *pt)
		}
	}

	// Sort filtered transactions Date DESC
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Date.After(filtered[j].Date)
	})

	return &FinancialReport{
		Timeframe:      timeframe,
		TimeframeLabel: timeframeLabel,
		StartDate:      start.Format("2006-01-02"),
		EndDate:        end.Format("2006-01-02"),
		DaysInPeriod:   days,
		AccountID:      accountID,
		CategoryFilter: categoryFilter,
		Currency:       s.GetCurrency(username),
		KPIs: ReportKPIs{
			TotalIncome:           totalIncome,
			TotalExpense:          totalExpense,
			NetSavings:            netSavings,
			SavingsRate:           savingsRate,
			DailyAvgSpend:         dailyAvgSpend,
			DailyAvgIncome:        dailyAvgIncome,
			TransactionCount:      len(filtered),
			IncomeCount:           incomeCount,
			ExpenseCount:          expenseCount,
			LargestExpenseAmount:  largestExpenseAmount,
			LargestExpenseNote:    largestExpenseNote,
			LargestExpenseDate:    largestExpenseDate,
			TopCategoryName:       topCatName,
			TopCategoryIcon:       topCatIcon,
			TopCategoryAmount:     topCatAmount,
			EmergencyRunwayMonths: emergencyRunway,
		},
		Timeline:            timeline,
		ExpenseCategories:   expenseCategories,
		IncomeCategories:    incomeCategories,
		TagsAnalytics:       tagsAnalytics,
		AccountDistribution: accountDistribution,
		Transactions:        filtered,
	}, nil
}

// ─── Debts & IOUs Methods ───────────────────────────────────────────────────

// Debt represents money owed by or to a user.
type Debt struct {
	ID         int        `json:"id"`
	Username   string     `json:"username"`
	PersonName string     `json:"person_name"`
	Amount     float64    `json:"amount"`
	AmountPaid float64    `json:"amount_paid"`
	Remaining  float64    `json:"remaining"`
	Type       string     `json:"type"` // "i_owe" (Liability/Debt) or "owing_me" (Asset/Loan)
	DueDate    *time.Time `json:"due_date,omitempty"`
	DueDateFmt string     `json:"due_date_fmt,omitempty"`
	Note       string     `json:"note"`
	Status     string     `json:"status"` // "unpaid", "partial", "settled"
	CreatedAt  time.Time  `json:"created_at"`
}

// DebtSummary holds summary metrics for debts and loans.
type DebtSummary struct {
	TotalOwedToUser float64 `json:"total_owed_to_user"` // sum of remaining where type == "owing_me"
	TotalUserOwes   float64 `json:"total_user_owes"`    // sum of remaining where type == "i_owe"
	NetBalance      float64 `json:"net_balance"`        // total_owed_to_user - total_user_owes
	CountOwingMe    int     `json:"count_owing_me"`     // active count
	CountIOwe       int     `json:"count_i_owe"`        // active count
	TotalSettled    int     `json:"total_settled"`
}

func (s *DBStore) CreateDebt(username, personName, debtType string, amount float64, dueDate *time.Time, note string) (*Debt, error) {

	personName = strings.TrimSpace(personName)
	if personName == "" {
		return nil, fmt.Errorf("person name is required")
	}
	if !validPositiveMoney(amount) {
		return nil, fmt.Errorf("amount must be greater than zero")
	}
	debtType = strings.ToLower(strings.TrimSpace(debtType))
	if debtType != "i_owe" && debtType != "owing_me" {
		debtType = "owing_me"
	}

	createdAt := s.now(username)
	res, err := s.db.Exec(
		"INSERT INTO debts (username, person_name, amount, amount_paid, type, due_date, note, status, created_at) VALUES (?, ?, ?, 0, ?, ?, ?, 'unpaid', ?)",
		username, personName, amount, debtType, dueDate, note, createdAt,
	)
	if err != nil {
		return nil, err
	}

	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}

	debt := &Debt{
		ID:         int(id),
		Username:   username,
		PersonName: personName,
		Amount:     amount,
		AmountPaid: 0,
		Remaining:  amount,
		Type:       debtType,
		DueDate:    dueDate,
		Note:       note,
		Status:     "unpaid",
		CreatedAt:  createdAt,
	}
	if dueDate != nil && !dueDate.IsZero() {
		debt.DueDateFmt = dueDate.Format("2006-01-02")
	}
	return debt, nil
}

func (s *DBStore) GetDebts(username string) ([]Debt, *DebtSummary, error) {

	rows, err := s.db.Query(
		"SELECT id, username, person_name, amount, amount_paid, type, due_date, note, status, created_at FROM debts WHERE username = ? ORDER BY CASE status WHEN 'unpaid' THEN 1 WHEN 'partial' THEN 2 ELSE 3 END, created_at DESC",
		username,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var debts []Debt
	summary := &DebtSummary{}

	for rows.Next() {
		var d Debt
		var dueDate sql.NullTime
		if err := rows.Scan(&d.ID, &d.Username, &d.PersonName, &d.Amount, &d.AmountPaid, &d.Type, &dueDate, &d.Note, &d.Status, &d.CreatedAt); err != nil {
			log.Printf("scan debt error: %v", err)
			continue
		}
		if dueDate.Valid {
			t := dueDate.Time
			d.DueDate = &t
			d.DueDateFmt = t.Format("2006-01-02")
		}

		rem := d.Amount - d.AmountPaid
		if rem < 0 {
			rem = 0
		}
		d.Remaining = rem

		if d.Status == "settled" {
			summary.TotalSettled++
		} else {
			if d.Type == "owing_me" {
				summary.TotalOwedToUser += rem
				summary.CountOwingMe++
			} else {
				summary.TotalUserOwes += rem
				summary.CountIOwe++
			}
		}

		debts = append(debts, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}

	summary.NetBalance = summary.TotalOwedToUser - summary.TotalUserOwes
	return debts, summary, nil
}

func (s *DBStore) GetDebtByID(id int, username string) (*Debt, error) {

	var d Debt
	var dueDate sql.NullTime
	err := s.db.QueryRow(
		"SELECT id, username, person_name, amount, amount_paid, type, due_date, note, status, created_at FROM debts WHERE id = ? AND username = ?",
		id, username,
	).Scan(&d.ID, &d.Username, &d.PersonName, &d.Amount, &d.AmountPaid, &d.Type, &dueDate, &d.Note, &d.Status, &d.CreatedAt)
	if err != nil {
		return nil, err
	}

	if dueDate.Valid {
		t := dueDate.Time
		d.DueDate = &t
		d.DueDateFmt = t.Format("2006-01-02")
	}
	rem := d.Amount - d.AmountPaid
	if rem < 0 {
		rem = 0
	}
	d.Remaining = rem
	return &d, nil
}

func (s *DBStore) UpdateDebt(id int, username, personName, debtType string, amount float64, dueDate *time.Time, note string) error {

	personName = strings.TrimSpace(personName)
	if personName == "" {
		return fmt.Errorf("person name is required")
	}
	if !validPositiveMoney(amount) {
		return fmt.Errorf("amount must be greater than zero")
	}
	// Normalize like CreateDebt does: a stray value such as "lent" would
	// otherwise bypass the owing_me/i_owe classification and silently
	// inflate TotalUserOwes.
	debtType = strings.ToLower(strings.TrimSpace(debtType))
	if debtType != "i_owe" && debtType != "owing_me" {
		debtType = "owing_me"
	}

	// Derive the status inside the UPDATE: recomputing it from a separate
	// read raced with RecordDebtPayment — a concurrent payment that just
	// settled the debt had its status clobbered back to partial/unpaid,
	// leaving a fully-paid debt treated as active by GetDebts and
	// SettleContactDebts.
	_, err := s.db.Exec(
		`UPDATE debts SET person_name = ?, type = ?, amount = ?, due_date = ?, note = ?,
		status = CASE
			WHEN amount_paid >= amount - 0.005 THEN 'settled'
			WHEN amount_paid > 0 THEN 'partial'
			ELSE 'unpaid'
		END
		WHERE id = ? AND username = ?`,
		personName, debtType, amount, dueDate, note, id, username,
	)
	if err != nil {
		return err
	}
	var n int
	if scanErr := s.db.QueryRow("SELECT COUNT(1) FROM debts WHERE id = ? AND username = ?", id, username).Scan(&n); scanErr == nil && n == 0 {
		return fmt.Errorf("debt not found")
	}
	return nil
}

func (s *DBStore) DeleteDebt(id int, username string) (bool, error) {

	res, err := s.db.Exec("DELETE FROM debts WHERE id = ? AND username = ?", id, username)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

func (s *DBStore) RecordDebtPayment(id int, username string, paymentAmount float64, paymentDate time.Time, logTransaction bool) (*Debt, error) {

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if !validPositiveMoney(paymentAmount) {
		return nil, fmt.Errorf("payment amount must be greater than zero")
	}

	var d Debt
	var dueDate sql.NullTime
	err = tx.QueryRow(
		"SELECT id, username, person_name, amount, amount_paid, type, due_date, note, status, created_at FROM debts WHERE id = ? AND username = ?",
		id, username,
	).Scan(&d.ID, &d.Username, &d.PersonName, &d.Amount, &d.AmountPaid, &d.Type, &dueDate, &d.Note, &d.Status, &d.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("debt not found: %w", err)
	}

	if d.Status == "settled" {
		return nil, fmt.Errorf("this debt is already fully settled")
	}

	remaining := d.Amount - d.AmountPaid
	if paymentAmount > remaining {
		paymentAmount = remaining
	}

	// Atomic increment with an in-statement cap: amount_paid derives from the
	// stored row inside one statement, so two concurrent payments cannot
	// double-apply, and the paid total can never exceed the debt amount.
	res, err := tx.Exec(
		"UPDATE debts SET amount_paid = MIN(amount_paid + ?, amount), status = CASE WHEN amount_paid + ? >= amount THEN 'settled' ELSE 'partial' END WHERE id = ? AND username = ? AND status != 'settled'",
		paymentAmount, paymentAmount, id, username,
	)
	if err != nil {
		return nil, err
	}
	if affected, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if affected == 0 {
		return nil, fmt.Errorf("this debt is already fully settled")
	}

	// Re-read within the transaction for accurate return values.
	if err := tx.QueryRow(
		"SELECT amount_paid, status FROM debts WHERE id = ? AND username = ?", id, username,
	).Scan(&d.AmountPaid, &d.Status); err != nil {
		return nil, err
	}
	newPaid := d.AmountPaid
	newStatus := d.Status

	d.AmountPaid = newPaid
	rem := d.Amount - newPaid
	if rem < 0 {
		rem = 0
	}
	d.Remaining = rem
	d.Status = newStatus

	if dueDate.Valid {
		t := dueDate.Time
		d.DueDate = &t
		d.DueDateFmt = t.Format("2006-01-02")
	}

	// Automatically record transaction into main ledger if requested
	if logTransaction {
		if paymentDate.IsZero() {
			paymentDate = s.now(username)
		}

		var txnType, category, txNote string
		if d.Type == "owing_me" {
			// Getting lent money back raises the balance but is not earned income.
			txnType = "income"
			category = "refunds"
			if d.Note != "" {
				txNote = fmt.Sprintf("Payment from %s: %s", d.PersonName, d.Note)
			} else {
				txNote = fmt.Sprintf("Payment from %s", d.PersonName)
			}
		} else {
			// User paid money owed -> Expense
			txnType = "expense"
			category = "bills"
			if d.Note != "" {
				txNote = fmt.Sprintf("Debt paid to %s: %s", d.PersonName, d.Note)
			} else {
				txNote = fmt.Sprintf("Debt paid to %s", d.PersonName)
			}
		}

		_, err = tx.Exec(
			"INSERT INTO transactions (username, amount, category, note, date, type, is_transfer) VALUES (?, ?, ?, ?, ?, ?, ?)",
			username, paymentAmount, category, txNote, paymentDate, txnType, d.Type == "owing_me",
		)
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &d, nil
}

// ─── Subscriptions & Recurring Bills ──────────────────────────────────────────

type Subscription struct {
	ID           int       `json:"id"`
	Username     string    `json:"username"`
	Name         string    `json:"name"`
	Amount       float64   `json:"amount"`
	AmountFmt    string    `json:"amount_fmt,omitempty"`
	Category     string    `json:"category"`
	BillingCycle string    `json:"billing_cycle"` // "monthly", "weekly", "yearly"
	NextDueDate  time.Time `json:"next_due_date"`
	DueDateFmt   string    `json:"due_date_fmt"`
	DaysUntil    int       `json:"days_until"`
	DueStatus    string    `json:"due_status"` // "overdue", "today", "soon", "upcoming"
	Status       string    `json:"status"`     // "active", "paused", "cancelled"
	CreatedAt    time.Time `json:"created_at"`
}

func (s *DBStore) GetSubscriptions(username string) ([]Subscription, error) {

	rows, err := s.db.Query(
		"SELECT id, username, name, amount, category, billing_cycle, next_due_date, status, created_at FROM subscriptions WHERE username = ? AND status != 'cancelled' ORDER BY next_due_date ASC",
		username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var subs []Subscription
	now := s.now(username)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	for rows.Next() {
		var sub Subscription
		if err := rows.Scan(&sub.ID, &sub.Username, &sub.Name, &sub.Amount, &sub.Category, &sub.BillingCycle, &sub.NextDueDate, &sub.Status, &sub.CreatedAt); err != nil {
			return nil, err
		}

		sub.DueDateFmt = sub.NextDueDate.Format("2006-01-02")
		dueDay := time.Date(sub.NextDueDate.Year(), sub.NextDueDate.Month(), sub.NextDueDate.Day(), 0, 0, 0, 0, sub.NextDueDate.Location())
		days := int(dueDay.Sub(today).Hours() / 24)
		sub.DaysUntil = days

		if days < 0 {
			sub.DueStatus = "overdue"
		} else if days == 0 {
			sub.DueStatus = "today"
		} else if days <= 3 {
			sub.DueStatus = "soon"
		} else {
			sub.DueStatus = "upcoming"
		}

		subs = append(subs, sub)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}

	if subs == nil {
		subs = []Subscription{}
	}
	return subs, nil
}

func (s *DBStore) AddSubscription(username, name string, amount float64, category, billingCycle string, nextDueDate time.Time) (*Subscription, error) {

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("subscription name is required")
	}
	if !validPositiveMoney(amount) {
		return nil, fmt.Errorf("amount must be greater than zero")
	}
	category = strings.ToLower(strings.TrimSpace(category))
	if category == "" {
		category = "bills"
	}
	billingCycle = strings.ToLower(strings.TrimSpace(billingCycle))
	if billingCycle != "weekly" && billingCycle != "yearly" {
		billingCycle = "monthly"
	}
	if nextDueDate.IsZero() {
		nextDueDate = s.now(username)
	}

	res, err := s.db.Exec(
		"INSERT INTO subscriptions (username, name, amount, category, billing_cycle, next_due_date, status, created_at) VALUES (?, ?, ?, ?, ?, ?, 'active', ?)",
		username, name, amount, category, billingCycle, nextDueDate, s.now(username),
	)
	if err != nil {
		return nil, err
	}

	id, _ := res.LastInsertId()
	sub := &Subscription{
		ID:           int(id),
		Username:     username,
		Name:         name,
		Amount:       amount,
		Category:     category,
		BillingCycle: billingCycle,
		NextDueDate:  nextDueDate,
		DueDateFmt:   nextDueDate.Format("2006-01-02"),
		Status:       "active",
		CreatedAt:    s.now(username),
	}

	now := s.now(username)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	dueDay := time.Date(nextDueDate.Year(), nextDueDate.Month(), nextDueDate.Day(), 0, 0, 0, 0, nextDueDate.Location())
	sub.DaysUntil = int(dueDay.Sub(today).Hours() / 24)
	if sub.DaysUntil < 0 {
		sub.DueStatus = "overdue"
	} else if sub.DaysUntil == 0 {
		sub.DueStatus = "today"
	} else if sub.DaysUntil <= 3 {
		sub.DueStatus = "soon"
	} else {
		sub.DueStatus = "upcoming"
	}

	return sub, nil
}

func (s *DBStore) UpdateSubscription(id int, username, name string, amount float64, category, billingCycle string, nextDueDate time.Time, status string) (*Subscription, error) {

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("subscription name is required")
	}
	if !validPositiveMoney(amount) {
		return nil, fmt.Errorf("amount must be greater than zero")
	}
	category = strings.ToLower(strings.TrimSpace(category))
	if category == "" {
		category = "bills"
	}
	billingCycle = strings.ToLower(strings.TrimSpace(billingCycle))
	if billingCycle != "weekly" && billingCycle != "yearly" {
		billingCycle = "monthly"
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "paused" && status != "cancelled" {
		status = "active"
	}

	res, err := s.db.Exec(
		"UPDATE subscriptions SET name = ?, amount = ?, category = ?, billing_cycle = ?, next_due_date = ?, status = ? WHERE id = ? AND username = ?",
		name, amount, category, billingCycle, nextDueDate, status, id, username,
	)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, fmt.Errorf("subscription not found")
	}

	sub := &Subscription{
		ID:           id,
		Username:     username,
		Name:         name,
		Amount:       amount,
		Category:     category,
		BillingCycle: billingCycle,
		NextDueDate:  nextDueDate,
		DueDateFmt:   nextDueDate.Format("2006-01-02"),
		Status:       status,
	}
	return sub, nil
}

func (s *DBStore) DeleteSubscription(id int, username string) (bool, error) {

	res, err := s.db.Exec("DELETE FROM subscriptions WHERE id = ? AND username = ?", id, username)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

func (s *DBStore) PaySubscription(id int, username string) (*Subscription, error) {

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var sub Subscription
	err = tx.QueryRow(
		"SELECT id, username, name, amount, category, billing_cycle, next_due_date, status, created_at FROM subscriptions WHERE id = ? AND username = ?",
		id, username,
	).Scan(&sub.ID, &sub.Username, &sub.Name, &sub.Amount, &sub.Category, &sub.BillingCycle, &sub.NextDueDate, &sub.Status, &sub.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("subscription not found: %w", err)
	}
	// Only active subscriptions can be paid: charging a cancelled or paused
	// subscription records a phantom expense and resurrects its due date.
	if sub.Status != "active" {
		return nil, fmt.Errorf("subscription is %s and cannot be paid", sub.Status)
	}

	// 1. Record expense transaction
	txNote := fmt.Sprintf("%s (%s bill)", sub.Name, sub.BillingCycle)
	_, err = tx.Exec(
		"INSERT INTO transactions (username, amount, category, note, date, type) VALUES (?, ?, ?, ?, ?, 'expense')",
		username, sub.Amount, sub.Category, txNote, s.now(username),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to log payment transaction: %w", err)
	}

	// 2. Advance next due date
	next := sub.NextDueDate
	switch strings.ToLower(sub.BillingCycle) {
	case "weekly":
		next = next.AddDate(0, 0, 7)
	case "yearly":
		next = next.AddDate(1, 0, 0)
	default:
		next = next.AddDate(0, 1, 0)
	}

	now := s.now(username)
	for next.Before(now) {
		switch strings.ToLower(sub.BillingCycle) {
		case "weekly":
			next = next.AddDate(0, 0, 7)
		case "yearly":
			next = next.AddDate(1, 0, 0)
		default:
			next = next.AddDate(0, 1, 0)
		}
	}

	// Compare-and-swap on the due date this payment was based on: if a
	// concurrent payment already advanced it, this one must not double-charge.
	res, err := tx.Exec(
		"UPDATE subscriptions SET next_due_date = ? WHERE id = ? AND username = ? AND next_due_date = ?",
		next, id, username, sub.NextDueDate,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to advance subscription due date: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if affected == 0 {
		return nil, fmt.Errorf("subscription payment was already processed by another request")
	}

	sub.NextDueDate = next
	sub.DueDateFmt = next.Format("2006-01-02")
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &sub, nil
}

func (s *DBStore) GetMonthlyCommitment(username string) (float64, error) {

	rows, err := s.db.Query(
		"SELECT amount, billing_cycle FROM subscriptions WHERE username = ? AND status = 'active'",
		username,
	)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var total float64
	for rows.Next() {
		var amount float64
		var cycle string
		if err := rows.Scan(&amount, &cycle); err != nil {
			return 0, err
		}
		switch strings.ToLower(cycle) {
		case "weekly":
			total += amount * 4.333
		case "yearly":
			total += amount / 12.0
		default: // monthly
			total += amount
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	return total, nil
}

// ─── Savings Goals & Virtual Pots ──────────────────────────────────────────

type Goal struct {
	ID            int        `json:"id"`
	Username      string     `json:"username"`
	Name          string     `json:"name"`
	TargetAmount  float64    `json:"target_amount"`
	SavedAmount   float64    `json:"saved_amount"`
	Remaining     float64    `json:"remaining"`
	Percentage    int        `json:"percentage"`
	TargetFmt     string     `json:"target_fmt,omitempty"`
	SavedFmt      string     `json:"saved_fmt,omitempty"`
	RemainingFmt  string     `json:"remaining_fmt,omitempty"`
	Category      string     `json:"category"`
	TargetDate    *time.Time `json:"target_date,omitempty"`
	TargetDateFmt string     `json:"target_date_fmt,omitempty"`
	DaysLeft      *int       `json:"days_left,omitempty"`
	Color         string     `json:"color"`
	Emoji         string     `json:"emoji"`
	Status        string     `json:"status"` // "in_progress", "completed"
	CreatedAt     time.Time  `json:"created_at"`
}

type GoalContribution struct {
	ID        int       `json:"id"`
	GoalID    int       `json:"goal_id"`
	Username  string    `json:"username"`
	Amount    float64   `json:"amount"`
	AmountFmt string    `json:"amount_fmt,omitempty"`
	Type      string    `json:"type"` // "deposit" or "withdrawal"
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
	DateFmt   string    `json:"date_fmt"`
}

type GoalSummary struct {
	TotalSaved      float64 `json:"total_saved"`
	TotalTarget     float64 `json:"total_target"`
	TotalRemaining  float64 `json:"total_remaining"`
	TotalSavedFmt   string  `json:"total_saved_fmt,omitempty"`
	TotalTargetFmt  string  `json:"total_target_fmt,omitempty"`
	TotalRemainFmt  string  `json:"total_remaining_fmt,omitempty"`
	TotalGoals      int     `json:"total_goals"`
	CompletedGoals  int     `json:"completed_goals"`
	InProgressGoals int     `json:"in_progress_goals"`
	OverallProgress int     `json:"overall_progress"`
}

func (s *DBStore) GetGoals(username string) ([]Goal, GoalSummary, error) {

	rows, err := s.db.Query(
		"SELECT id, username, name, target_amount, saved_amount, category, target_date, color, emoji, status, created_at FROM goals WHERE username = ? ORDER BY status ASC, created_at DESC",
		username,
	)
	if err != nil {
		return nil, GoalSummary{}, err
	}
	defer rows.Close()

	var goals []Goal
	var summary GoalSummary
	now := s.now(username)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	for rows.Next() {
		var g Goal
		var targetDate sql.NullTime
		if err := rows.Scan(&g.ID, &g.Username, &g.Name, &g.TargetAmount, &g.SavedAmount, &g.Category, &targetDate, &g.Color, &g.Emoji, &g.Status, &g.CreatedAt); err != nil {
			return nil, GoalSummary{}, err
		}

		if targetDate.Valid {
			t := targetDate.Time
			g.TargetDate = &t
			g.TargetDateFmt = t.Format("2006-01-02")
			targetDay := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
			days := int(targetDay.Sub(today).Hours() / 24)
			g.DaysLeft = &days
		}

		rem := g.TargetAmount - g.SavedAmount
		if rem < 0 {
			rem = 0
		}
		g.Remaining = rem

		pct := 0
		if g.TargetAmount > 0 {
			pct = int((g.SavedAmount / g.TargetAmount) * 100)
			if pct > 100 {
				pct = 100
			}
		}
		g.Percentage = pct

		if g.Color == "" {
			g.Color = "#10B981"
		}

		summary.TotalSaved += g.SavedAmount
		summary.TotalTarget += g.TargetAmount
		summary.TotalRemaining += rem
		summary.TotalGoals++
		if g.Status == "completed" || g.SavedAmount >= g.TargetAmount {
			summary.CompletedGoals++
		} else {
			summary.InProgressGoals++
		}

		goals = append(goals, g)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, GoalSummary{}, err
	}

	if goals == nil {
		goals = []Goal{}
	}

	if summary.TotalTarget > 0 {
		summary.OverallProgress = int((summary.TotalSaved / summary.TotalTarget) * 100)
		if summary.OverallProgress > 100 {
			summary.OverallProgress = 100
		}
	}

	return goals, summary, nil
}

func (s *DBStore) GetGoalByID(id int, username string) (*Goal, []GoalContribution, error) {

	var g Goal
	var targetDate sql.NullTime
	err := s.db.QueryRow(
		"SELECT id, username, name, target_amount, saved_amount, category, target_date, color, emoji, status, created_at FROM goals WHERE id = ? AND username = ?",
		id, username,
	).Scan(&g.ID, &g.Username, &g.Name, &g.TargetAmount, &g.SavedAmount, &g.Category, &targetDate, &g.Color, &g.Emoji, &g.Status, &g.CreatedAt)
	if err != nil {
		return nil, nil, fmt.Errorf("goal not found: %w", err)
	}

	if targetDate.Valid {
		t := targetDate.Time
		g.TargetDate = &t
		g.TargetDateFmt = t.Format("2006-01-02")
	}

	rem := g.TargetAmount - g.SavedAmount
	if rem < 0 {
		rem = 0
	}
	g.Remaining = rem

	pct := 0
	if g.TargetAmount > 0 {
		pct = int((g.SavedAmount / g.TargetAmount) * 100)
		if pct > 100 {
			pct = 100
		}
	}
	g.Percentage = pct

	// Fetch contributions history
	cRows, err := s.db.Query(
		"SELECT id, goal_id, username, amount, type, note, created_at FROM goal_contributions WHERE goal_id = ? ORDER BY created_at DESC LIMIT 50",
		id,
	)
	var contributions []GoalContribution
	if err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var c GoalContribution
			if err := cRows.Scan(&c.ID, &c.GoalID, &c.Username, &c.Amount, &c.Type, &c.Note, &c.CreatedAt); err == nil {
				c.DateFmt = c.CreatedAt.Format("Jan 02, 2006 15:04")
				contributions = append(contributions, c)
			}
		}
		if err := cRows.Err(); err != nil {
			return nil, nil, fmt.Errorf("failed to read goal contributions: %w", err)
		}
	}
	if contributions == nil {
		contributions = []GoalContribution{}
	}

	return &g, contributions, nil
}

func (s *DBStore) CreateGoal(username, name string, targetAmount float64, targetDate *time.Time, emoji, color, category string) (*Goal, error) {
	emoji, color = sanitizeIcon(emoji), sanitizeColor(color)

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("goal name is required")
	}
	if !validPositiveMoney(targetAmount) {
		return nil, fmt.Errorf("target amount must be greater than zero")
	}
	emoji = strings.TrimSpace(emoji)
	color = strings.TrimSpace(color)
	color = strings.TrimSpace(color)
	if color == "" {
		color = "#10B981"
	}
	category = strings.ToLower(strings.TrimSpace(category))
	if category == "" {
		category = "savings"
	}

	res, err := s.db.Exec(
		"INSERT INTO goals (username, name, target_amount, saved_amount, category, target_date, color, emoji, status, created_at) VALUES (?, ?, ?, 0, ?, ?, ?, ?, 'in_progress', ?)",
		username, name, targetAmount, category, targetDate, color, emoji, s.now(username),
	)
	if err != nil {
		return nil, err
	}

	id, _ := res.LastInsertId()
	g := &Goal{
		ID:           int(id),
		Username:     username,
		Name:         name,
		TargetAmount: targetAmount,
		SavedAmount:  0,
		Remaining:    targetAmount,
		Percentage:   0,
		Category:     category,
		TargetDate:   targetDate,
		Color:        color,
		Emoji:        emoji,
		Status:       "in_progress",
		CreatedAt:    s.now(username),
	}
	if targetDate != nil {
		g.TargetDateFmt = targetDate.Format("2006-01-02")
	}
	return g, nil
}

func (s *DBStore) UpdateGoal(id int, username, name string, targetAmount float64, targetDate *time.Time, emoji, color, category, status string) (*Goal, error) {
	emoji, color = sanitizeIcon(emoji), sanitizeColor(color)

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("goal name is required")
	}
	if !validPositiveMoney(targetAmount) {
		return nil, fmt.Errorf("target amount must be greater than zero")
	}
	if color == "" {
		color = "#10B981"
	}
	if category == "" {
		category = "savings"
	}
	if status != "completed" {
		status = "in_progress"
	}

	res, err := s.db.Exec(
		"UPDATE goals SET name = ?, target_amount = ?, target_date = ?, color = ?, emoji = ?, category = ?, status = ? WHERE id = ? AND username = ?",
		name, targetAmount, targetDate, color, emoji, category, status, id, username,
	)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, fmt.Errorf("goal not found")
	}

	g := &Goal{
		ID:           id,
		Username:     username,
		Name:         name,
		TargetAmount: targetAmount,
		Category:     category,
		TargetDate:   targetDate,
		Color:        color,
		Emoji:        emoji,
		Status:       status,
	}
	if targetDate != nil {
		g.TargetDateFmt = targetDate.Format("2006-01-02")
	}
	return g, nil
}

// DeleteGoal removes a goal and returns the money still set aside in it to the
// wallets it came from. Savings that never came from a wallet are not returned,
// since that would create money. It reports how much went back.
func (s *DBStore) DeleteGoal(id int, username string) (returned float64, deleted bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var name string
	var saved float64
	err = tx.QueryRow("SELECT name, saved_amount FROM goals WHERE id = ? AND username = ?", id, username).Scan(&name, &saved)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	refunds, err := goalRefunds(tx, id, username, saved)
	if err != nil {
		return 0, false, err
	}
	for _, r := range refunds {
		if _, err := tx.Exec(
			"INSERT INTO transactions (username, amount, category, note, date, type, account_id, is_transfer, goal_id) VALUES (?, ?, 'savings', ?, ?, 'income', ?, 1, ?)",
			username, r.amount, fmt.Sprintf("Returned from deleted goal [%s]", name), s.now(username), r.accountID, id,
		); err != nil {
			return 0, false, err
		}
		returned += r.amount
	}
	if _, err := tx.Exec("DELETE FROM goal_contributions WHERE goal_id = ? AND username = ?", id, username); err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec("DELETE FROM goals WHERE id = ? AND username = ?", id, username); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return returned, true, nil
}

type goalRefund struct {
	accountID int
	amount    float64
}

// goalRefunds works out what each wallet is owed when a goal holding saved is
// deleted, from the transactions that moved money in and out of it.
func goalRefunds(tx *sql.Tx, id int, username string, saved float64) ([]goalRefund, error) {
	rows, err := tx.Query(`
		SELECT COALESCE(account_id, 0), SUM(CASE WHEN type = 'expense' THEN amount ELSE -amount END)
		FROM transactions WHERE username = ? AND goal_id = ?
		GROUP BY COALESCE(account_id, 0) ORDER BY 1`, username, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var moved []goalRefund
	total := 0.0
	for rows.Next() {
		var r goalRefund
		if err := rows.Scan(&r.accountID, &r.amount); err != nil {
			return nil, err
		}
		total += r.amount
		moved = append(moved, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	left := math.Min(total, saved)
	var refunds []goalRefund
	for _, r := range moved {
		r.amount = math.Round(math.Min(r.amount, left)*100) / 100
		if r.amount <= 0 {
			continue
		}
		left -= r.amount
		refunds = append(refunds, r)
	}
	return refunds, nil
}

// linkGoalTransactions updates goal deposits and withdrawals recorded before
// goal_id existed: it links each to its goal and marks it as a transfer, so
// saving stops counting as spending. Rows it can't match to a goal, such as
// those of deleted goals, get goal_id -1 and otherwise stay as they are.
func (s *DBStore) linkGoalTransactions() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	type entry struct {
		id, goalID             int
		user, kind, note, goal string
		amount                 float64
		at                     time.Time
		used                   bool
	}
	read := func(query string, scan func(*sql.Rows, *entry) error) (out []*entry, err error) {
		rows, err := tx.Query(query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			e := &entry{}
			if err := scan(rows, e); err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, rows.Err()
	}

	old, err := read(`SELECT id, username, type, COALESCE(note, ''), amount, date FROM transactions
		WHERE goal_id = 0 AND category = 'savings'
		AND ((type = 'expense' AND note LIKE 'Deposit to Goal [%') OR (type = 'income' AND note LIKE 'Withdrawal from Goal [%'))`,
		func(r *sql.Rows, e *entry) error {
			return r.Scan(&e.id, &e.user, &e.kind, &e.note, &e.amount, &e.at)
		})
	if err != nil || len(old) == 0 {
		return err
	}
	ledger, err := read(`SELECT c.goal_id, c.username, CASE c.type WHEN 'deposit' THEN 'expense' ELSE 'income' END, COALESCE(c.note, ''), c.amount, c.created_at, g.name
		FROM goal_contributions c JOIN goals g ON g.id = c.goal_id AND g.username = c.username`,
		func(r *sql.Rows, e *entry) error {
			return r.Scan(&e.goalID, &e.user, &e.kind, &e.note, &e.amount, &e.at, &e.goal)
		})
	if err != nil {
		return err
	}

	match := func(t *entry, same func(c *entry) bool) {
		for _, c := range ledger {
			if !c.used && t.goalID == 0 && c.user == t.user && c.kind == t.kind && c.amount == t.amount &&
				strings.HasSuffix(t.note, "]: "+c.note) && same(c) {
				t.goalID, c.used = c.goalID, true
			}
		}
	}
	// Both rows were written together, so the time identifies the goal even if
	// it was renamed. Fall back to the name if the user changed the date.
	for _, t := range old {
		match(t, func(c *entry) bool {
			return t.at.Sub(c.at).Abs() < 10*time.Second && strings.Contains(t.note, "["+c.goal+"]: ")
		})
	}
	for _, t := range old {
		match(t, func(c *entry) bool { return t.at.Sub(c.at).Abs() < 10*time.Second })
	}
	for _, t := range old {
		match(t, func(c *entry) bool { return strings.Contains(t.note, "["+c.goal+"]: ") })
	}

	for _, t := range old {
		if t.goalID == 0 {
			t.goalID = -1
		}
		if _, err := tx.Exec("UPDATE transactions SET goal_id = ?, is_transfer = CASE WHEN ? > 0 THEN 1 ELSE is_transfer END WHERE id = ? AND goal_id = 0",
			t.goalID, t.goalID, t.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *DBStore) DepositToGoal(id int, username string, amount float64, note string, logTransaction bool) (*Goal, error) {

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if !validPositiveMoney(amount) {
		return nil, fmt.Errorf("deposit amount must be greater than zero")
	}

	var g Goal
	var targetDate sql.NullTime
	err = tx.QueryRow(
		"SELECT id, username, name, target_amount, saved_amount, category, target_date, color, emoji, status, created_at FROM goals WHERE id = ? AND username = ?",
		id, username,
	).Scan(&g.ID, &g.Username, &g.Name, &g.TargetAmount, &g.SavedAmount, &g.Category, &targetDate, &g.Color, &g.Emoji, &g.Status, &g.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("goal not found: %w", err)
	}

	// Atomic increment + status flip: derive the new value from the stored row
	// inside one statement so concurrent deposits and withdrawals cannot lose
	// updates (the balance is never read-then-blind-written).
	_, err = tx.Exec(
		"UPDATE goals SET saved_amount = saved_amount + ?, status = CASE WHEN saved_amount + ? >= target_amount THEN 'completed' ELSE status END WHERE id = ? AND username = ?",
		amount, amount, id, username,
	)
	if err != nil {
		return nil, err
	}

	// Re-read within the transaction for accurate return values.
	if err := tx.QueryRow(
		"SELECT saved_amount, status FROM goals WHERE id = ? AND username = ?", id, username,
	).Scan(&g.SavedAmount, &g.Status); err != nil {
		return nil, err
	}
	newSaved := g.SavedAmount
	newStatus := g.Status

	// Record contribution
	if note == "" {
		note = "Deposit into savings goal"
	}
	_, err = tx.Exec(
		"INSERT INTO goal_contributions (goal_id, username, amount, type, note, created_at) VALUES (?, ?, ?, 'deposit', ?, ?)",
		id, username, amount, note, s.now(username),
	)

	if err != nil {
		return nil, err
	}

	// Move the money out of the wallet if requested. Setting money aside is not spending.
	if logTransaction {
		txNote := fmt.Sprintf("Deposit to Goal [%s]: %s", g.Name, note)
		_, err = tx.Exec(
			"INSERT INTO transactions (username, amount, category, note, date, type, is_transfer, goal_id) VALUES (?, ?, 'savings', ?, ?, 'expense', 1, ?)",
			username, amount, txNote, s.now(username), id,
		)
		if err != nil {
			return nil, err
		}
	}

	g.SavedAmount = newSaved
	rem := g.TargetAmount - newSaved
	if rem < 0 {
		rem = 0
	}
	g.Remaining = rem
	g.Status = newStatus
	pct := 0
	if g.TargetAmount > 0 {
		pct = int((newSaved / g.TargetAmount) * 100)
	}
	if pct > 100 {
		pct = 100
	}
	g.Percentage = pct
	if targetDate.Valid {
		t := targetDate.Time
		g.TargetDate = &t
		g.TargetDateFmt = t.Format("2006-01-02")
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &g, nil
}

func (s *DBStore) WithdrawFromGoal(id int, username string, amount float64, note string, logTransaction bool) (*Goal, error) {

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if !validPositiveMoney(amount) {
		return nil, fmt.Errorf("withdrawal amount must be greater than zero")
	}

	var g Goal
	var targetDate sql.NullTime
	err = tx.QueryRow(
		"SELECT id, username, name, target_amount, saved_amount, category, target_date, color, emoji, status, created_at FROM goals WHERE id = ? AND username = ?",
		id, username,
	).Scan(&g.ID, &g.Username, &g.Name, &g.TargetAmount, &g.SavedAmount, &g.Category, &targetDate, &g.Color, &g.Emoji, &g.Status, &g.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("goal not found: %w", err)
	}

	if amount > g.SavedAmount {
		return nil, fmt.Errorf("cannot withdraw more than current saved amount (%.2f)", g.SavedAmount)
	}

	// Atomic guarded decrement: the WHERE clause re-checks the stored balance
	// at execution time, so two concurrent withdrawals cannot both pass the
	// funds check and drive saved_amount negative (the read above only
	// provides a friendly error message).
	res, err := tx.Exec(
		"UPDATE goals SET saved_amount = saved_amount - ?, status = CASE WHEN saved_amount - ? < target_amount THEN 'in_progress' ELSE status END WHERE id = ? AND username = ? AND saved_amount >= ?",
		amount, amount, id, username, amount,
	)
	if err != nil {
		return nil, err
	}
	if affected, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if affected == 0 {
		return nil, fmt.Errorf("cannot withdraw more than current saved amount (%.2f)", g.SavedAmount)
	}

	// Re-read within the transaction for accurate return values.
	if err := tx.QueryRow(
		"SELECT saved_amount, status FROM goals WHERE id = ? AND username = ?", id, username,
	).Scan(&g.SavedAmount, &g.Status); err != nil {
		return nil, err
	}
	newSaved := g.SavedAmount
	newStatus := g.Status

	// Record contribution
	if note == "" {
		note = "Withdrawal from savings goal"
	}
	_, err = tx.Exec(
		"INSERT INTO goal_contributions (goal_id, username, amount, type, note, created_at) VALUES (?, ?, ?, 'withdrawal', ?, ?)",
		id, username, amount, note, s.now(username),
	)

	if err != nil {
		return nil, err
	}

	// Move the money back to the wallet if requested. It is not income.
	if logTransaction {
		txNote := fmt.Sprintf("Withdrawal from Goal [%s]: %s", g.Name, note)
		_, err = tx.Exec(
			"INSERT INTO transactions (username, amount, category, note, date, type, is_transfer, goal_id) VALUES (?, ?, 'savings', ?, ?, 'income', 1, ?)",
			username, amount, txNote, s.now(username), id,
		)
		if err != nil {
			return nil, err
		}
	}

	g.SavedAmount = newSaved
	rem := g.TargetAmount - newSaved
	if rem < 0 {
		rem = 0
	}
	g.Remaining = rem
	g.Status = newStatus
	pct := 0
	if g.TargetAmount > 0 {
		pct = int((newSaved / g.TargetAmount) * 100)
	}
	if pct > 100 {
		pct = 100
	}
	g.Percentage = pct
	if targetDate.Valid {
		t := targetDate.Time
		g.TargetDate = &t
		g.TargetDateFmt = t.Format("2006-01-02")
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &g, nil
}

// ─── Custom Categories & Tags ───────────────────────────────────────────────

type Category struct {
	ID        int       `json:"id"`
	Username  string    `json:"username"`
	Name      string    `json:"name"`
	Label     string    `json:"label"`
	Slug      string    `json:"slug"`
	Key       string    `json:"key"`
	Type      string    `json:"type"` // "expense" or "income"
	Color     string    `json:"color"`
	Emoji     string    `json:"emoji"`
	Icon      string    `json:"icon"`
	IsDefault bool      `json:"is_default"`
	TxCount   int       `json:"tx_count"`
	CreatedAt time.Time `json:"created_at"`
}

var defaultCategoryPresets = []struct {
	Name  string
	Slug  string
	Type  string
	Color string
	Emoji string
}{
	// Expense
	{"Food & Dining", "food", "expense", "#F59E0B", ""},
	{"Transportation", "transport", "expense", "#3B82F6", ""},
	{"Housing & Utilities", "housing", "expense", "#8B5CF6", ""},
	{"Entertainment", "entertainment", "expense", "#EC4899", ""},
	{"Shopping & Retail", "shopping", "expense", "#10B981", ""},
	{"Healthcare & Medical", "healthcare", "expense", "#EF4444", ""},
	{"Education & Courses", "education", "expense", "#6366F1", ""},
	{"Bills & Subscriptions", "bills", "expense", "#06B6D4", ""},
	{"Personal Care", "personal", "expense", "#F43F5E", ""},
	{"Savings & Vaults", "savings", "expense", "#14B8A6", ""},
	{"General Expense", "other", "expense", "#64748B", ""},

	// Income
	{"Salary & Wages", "salary", "income", "#10B981", ""},
	{"Freelance & Side Hustle", "freelance", "income", "#3B82F6", ""},
	{"Investments & Dividends", "investments", "income", "#8B5CF6", ""},
	{"Business & Sales", "business", "income", "#F59E0B", ""},
	{"Rental Income", "rental", "income", "#06B6D4", ""},
	{"Gifts & Grants", "gifts", "income", "#EC4899", ""},
	{"Refunds & Cashback", "refunds", "income", "#14B8A6", ""},
	{"Other Income", "other_income", "income", "#64748B", ""},
}

func (s *DBStore) EnsureDefaultCategories(username string) error {
	var count int
	err := s.db.QueryRow("SELECT COUNT(1) FROM categories WHERE username = ?", username).Scan(&count)
	if err != nil || count > 0 {
		return err
	}

	// One statement, so that two first page loads at the same moment cannot
	// both find no categories and each add the full set.
	now := s.now(username)
	var values []string
	var args []any
	for i, d := range defaultCategoryPresets {
		values = append(values, "SELECT ? AS ord, ? AS name, ? AS slug, ? AS type, ? AS color, ? AS emoji")
		args = append(args, i, d.Name, d.Slug, d.Type, d.Color, d.Emoji)
	}
	args = append([]any{username, now}, append(args, username)...)
	_, err = s.db.Exec(`
		INSERT INTO categories (username, name, slug, type, color, emoji, is_default, created_at)
		SELECT ?, d.name, d.slug, d.type, d.color, d.emoji, 1, ?
		FROM (`+strings.Join(values, " UNION ALL ")+`) AS d
		WHERE NOT EXISTS (SELECT 1 FROM categories WHERE username = ?)
		ORDER BY d.ord`, args...)
	return err
}

func (s *DBStore) GetCategories(username string) ([]Category, error) {
	_ = s.EnsureDefaultCategories(username)

	txCounts := make(map[string]int)
	countRows, err := s.db.Query("SELECT category, COUNT(1) FROM transactions WHERE username = ? GROUP BY category", username)
	if err == nil {
		defer countRows.Close()
		for countRows.Next() {
			var cat string
			var c int
			if err := countRows.Scan(&cat, &c); err == nil {
				txCounts[strings.ToLower(cat)] = c
			}
		}
		if err := countRows.Err(); err != nil {
			return nil, err
		}
	}

	rows, err := s.db.Query(
		"SELECT id, username, name, slug, type, color, emoji, is_default, created_at FROM categories WHERE username = ? ORDER BY type DESC, is_default DESC, name ASC",
		username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var categories []Category
	for rows.Next() {
		var cat Category
		if err := rows.Scan(&cat.ID, &cat.Username, &cat.Name, &cat.Slug, &cat.Type, &cat.Color, &cat.Emoji, &cat.IsDefault, &cat.CreatedAt); err != nil {
			continue
		}
		cat.Label = cat.Name
		cat.Key = cat.Slug
		cat.Icon = cat.Emoji
		cat.TxCount = txCounts[strings.ToLower(cat.Slug)]
		if cat.TxCount == 0 {
			cat.TxCount = txCounts[strings.ToLower(cat.Name)]
		}
		categories = append(categories, cat)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if categories == nil {
		categories = []Category{}
	}
	return categories, nil
}

func (s *DBStore) CreateCategory(username, name, catType, emoji, color string) (*Category, error) {
	emoji, color = sanitizeIcon(emoji), sanitizeColor(color)

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("category name is required")
	}
	catType = strings.ToLower(strings.TrimSpace(catType))
	if catType != "income" {
		catType = "expense"
	}
	emoji = strings.TrimSpace(emoji)
	color = strings.TrimSpace(color)
	if color == "" {
		color = "#10B981"
	}

	slug := strings.ToLower(name)
	slug = strings.ReplaceAll(slug, " ", "_")
	slug = strings.ReplaceAll(slug, "&", "and")

	var count int
	_ = s.db.QueryRow("SELECT COUNT(1) FROM categories WHERE username = ? AND (LOWER(name) = LOWER(?) OR slug = ?)", username, name, slug).Scan(&count)
	if count > 0 {
		return nil, fmt.Errorf("a category with this name already exists")
	}

	now := s.now(username)
	res, err := s.db.Exec(
		"INSERT INTO categories (username, name, slug, type, color, emoji, is_default, created_at) VALUES (?, ?, ?, ?, ?, ?, 0, ?)",
		username, name, slug, catType, color, emoji, now,
	)
	if err != nil {
		return nil, err
	}

	id, _ := res.LastInsertId()
	return &Category{
		ID:        int(id),
		Username:  username,
		Name:      name,
		Label:     name,
		Slug:      slug,
		Key:       slug,
		Type:      catType,
		Color:     color,
		Emoji:     emoji,
		Icon:      emoji,
		IsDefault: false,
		TxCount:   0,
		CreatedAt: now,
	}, nil
}

func (s *DBStore) UpdateCategory(id int, username, name, emoji, color string) (*Category, error) {
	emoji, color = sanitizeIcon(emoji), sanitizeColor(color)

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("category name is required")
	}
	if color == "" {
		color = "#10B981"
	}

	var cat Category
	err := s.db.QueryRow("SELECT id, username, name, slug, type, is_default, created_at FROM categories WHERE id = ? AND username = ?", id, username).
		Scan(&cat.ID, &cat.Username, &cat.Name, &cat.Slug, &cat.Type, &cat.IsDefault, &cat.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("category not found")
	}

	_, err = s.db.Exec("UPDATE categories SET name = ?, emoji = ?, color = ? WHERE id = ? AND username = ?", name, emoji, color, id, username)
	if err != nil {
		return nil, err
	}

	cat.Name = name
	cat.Label = name
	cat.Key = cat.Slug
	cat.Emoji = emoji
	cat.Icon = emoji
	cat.Color = color
	return &cat, nil
}

func (s *DBStore) DeleteCategory(id int, username string, reassignTo ...string) (bool, error) {

	var cat Category
	err := s.db.QueryRow("SELECT id, slug, is_default FROM categories WHERE id = ? AND username = ?", id, username).Scan(&cat.ID, &cat.Slug, &cat.IsDefault)
	if err != nil {
		return false, fmt.Errorf("category not found")
	}

	newCat := "other"
	if len(reassignTo) > 0 && strings.TrimSpace(reassignTo[0]) != "" {
		newCat = strings.TrimSpace(reassignTo[0])
	}

	// Reassignment and delete in one transaction: if the delete fails the
	// transactions must not stay reassigned.
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	if _, err := tx.Exec("UPDATE transactions SET category = ? WHERE username = ? AND (category = ? OR category = ?)", newCat, username, cat.Slug, cat.Name); err != nil {
		return false, err
	}

	res, err := tx.Exec("DELETE FROM categories WHERE id = ? AND username = ?", id, username)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	return true, tx.Commit()
}

// ─── Multi-Account & Wallet Methods ──────────────────────────────────────────

type Account struct {
	ID             int       `json:"id"`
	Username       string    `json:"username"`
	Name           string    `json:"name"`
	Type           string    `json:"type"` // bank, mobile_money, cash, savings, credit, other
	Currency       string    `json:"currency"`
	InitialBalance float64   `json:"initial_balance"`
	CurrentBalance float64   `json:"current_balance"`
	Color          string    `json:"color"`
	Icon           string    `json:"icon"`
	IsDefault      bool      `json:"is_default"`
	TxCount        int       `json:"tx_count"`
	CreatedAt      time.Time `json:"created_at"`
}

type AccountTransfer struct {
	ID              int       `json:"id"`
	Username        string    `json:"username"`
	FromAccountID   int       `json:"from_account_id"`
	FromAccountName string    `json:"from_account_name,omitempty"`
	FromAccountIcon string    `json:"from_account_icon,omitempty"`
	ToAccountID     int       `json:"to_account_id"`
	ToAccountName   string    `json:"to_account_name,omitempty"`
	ToAccountIcon   string    `json:"to_account_icon,omitempty"`
	Amount          float64   `json:"amount"`
	Note            string    `json:"note"`
	Date            time.Time `json:"date"`
	CreatedAt       time.Time `json:"created_at"`
}

// ensureDefaultAccounts gives a user the three starter wallets if they have none.
// It is one INSERT ... SELECT ... WHERE NOT EXISTS statement, so concurrent first
// requests (the dashboard fires several at once) can't create duplicates or a
// partial set: the statement inserts all three wallets or nothing.
func (s *DBStore) ensureDefaultAccounts(username string) error {
	curr := "₦"
	var userCurr sql.NullString
	_ = s.db.QueryRow("SELECT currency FROM users WHERE username = ?", username).Scan(&userCurr)
	if userCurr.Valid && userCurr.String != "" {
		curr = userCurr.String
	}

	_, err := s.db.Exec(`
		INSERT INTO accounts (username, name, type, currency, initial_balance, color, icon, is_default, created_at)
		SELECT ?, d.name, d.type, ?, 0, d.color, d.icon, d.is_default, ?
		FROM (
			SELECT 1 AS ord, 'Main Bank' AS name, 'bank' AS type, '#3B82F6' AS color, '' AS icon, 1 AS is_default
			UNION ALL SELECT 2, 'Mobile Money', 'mobile_money', '#10B981', '', 0
			UNION ALL SELECT 3, 'Cash / Wallet', 'cash', '#F59E0B', '', 0
		) AS d
		WHERE NOT EXISTS (SELECT 1 FROM accounts WHERE username = ?)
		ORDER BY d.ord`,
		username, curr, s.now(username), username,
	)
	return err
}

func (s *DBStore) GetAccounts(username string) ([]Account, error) {
	_ = s.ensureDefaultAccounts(username)

	rows, err := s.db.Query(
		"SELECT id, username, name, type, currency, initial_balance, color, icon, is_default, created_at FROM accounts WHERE username = ? ORDER BY is_default DESC, id ASC",
		username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var accounts []Account
	var defaultAccID int
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.ID, &a.Username, &a.Name, &a.Type, &a.Currency, &a.InitialBalance, &a.Color, &a.Icon, &a.IsDefault, &a.CreatedAt); err != nil {
			continue
		}
		if a.IsDefault && defaultAccID == 0 {
			defaultAccID = a.ID
		}
		a.CurrentBalance = a.InitialBalance
		accounts = append(accounts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(accounts) == 0 {
		return []Account{}, nil
	}
	if defaultAccID == 0 {
		defaultAccID = accounts[0].ID
	}

	// Sum income and expenses per account from transactions. Query and
	// iteration errors are propagated: silently degrading to initial_balance
	// returned wrong numbers with HTTP 200 when the DB failed.
	incomeByAcc := make(map[int]float64)
	expenseByAcc := make(map[int]float64)
	txCountByAcc := make(map[int]int)

	txRows, err := s.db.Query(
		"SELECT COALESCE(account_id, 0), type, SUM(amount), COUNT(1) FROM transactions WHERE username = ? GROUP BY COALESCE(account_id, 0), type",
		username,
	)
	if err != nil {
		return nil, err
	}
	for txRows.Next() {
		var accID int
		var txnType string
		var sumAmt float64
		var cnt int
		if err := txRows.Scan(&accID, &txnType, &sumAmt, &cnt); err != nil {
			log.Printf("account aggregate scan error: %v", err)
			continue
		}
		if accID == 0 {
			accID = defaultAccID
		}
		txCountByAcc[accID] += cnt
		switch txnType {
		case "income":
			incomeByAcc[accID] += sumAmt
		case "expense":
			expenseByAcc[accID] += sumAmt
		}
	}
	if err := txRows.Err(); err != nil {
		txRows.Close()
		return nil, err
	}
	txRows.Close()

	// Transfers Out
	outRows, err := s.db.Query(
		"SELECT from_account_id, SUM(amount) FROM account_transfers WHERE username = ? GROUP BY from_account_id",
		username,
	)
	if err != nil {
		return nil, err
	}
	transfersOut := make(map[int]float64)
	for outRows.Next() {
		var fID int
		var amt float64
		if err := outRows.Scan(&fID, &amt); err != nil {
			log.Printf("transfer aggregate scan error: %v", err)
			continue
		}
		transfersOut[fID] += amt
	}
	if err := outRows.Err(); err != nil {
		outRows.Close()
		return nil, err
	}
	outRows.Close()

	// Transfers In
	inRows, err := s.db.Query(
		"SELECT to_account_id, SUM(amount) FROM account_transfers WHERE username = ? GROUP BY to_account_id",
		username,
	)
	if err != nil {
		return nil, err
	}
	transfersIn := make(map[int]float64)
	for inRows.Next() {
		var tID int
		var amt float64
		if err := inRows.Scan(&tID, &amt); err != nil {
			log.Printf("transfer aggregate scan error: %v", err)
			continue
		}
		transfersIn[tID] += amt
	}
	if err := inRows.Err(); err != nil {
		inRows.Close()
		return nil, err
	}
	inRows.Close()

	for i := range accounts {
		id := accounts[i].ID
		inc := incomeByAcc[id]
		exp := expenseByAcc[id]
		tIn := transfersIn[id]
		tOut := transfersOut[id]
		accounts[i].CurrentBalance = accounts[i].InitialBalance + inc - exp + tIn - tOut
		accounts[i].TxCount = txCountByAcc[id]
	}

	return accounts, nil
}

func (s *DBStore) GetAccountByID(id int, username string) (*Account, error) {
	accounts, err := s.GetAccounts(username)
	if err != nil {
		return nil, err
	}
	for _, a := range accounts {
		if a.ID == id {
			return &a, nil
		}
	}
	return nil, fmt.Errorf("account not found")
}

func (s *DBStore) CreateAccount(username, name, accType, currency, color, icon string, initialBalance float64, isDefault bool) (*Account, error) {
	// Negative balances are legitimate (overdrawn accounts), but NaN/Inf and
	// absurd magnitudes would poison balance aggregates.
	if !validMoney(initialBalance) {
		return nil, fmt.Errorf("invalid initial balance")
	}
	icon, color = sanitizeIcon(icon), sanitizeColor(color)

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("account name is required")
	}
	accType = strings.TrimSpace(accType)
	if accType == "" {
		accType = "bank"
	}
	if color == "" {
		color = "#3B82F6"
	}
	if currency == "" {
		currency = "₦"
	}

	// Demote + insert in one transaction so concurrent account creations
	// can't end up with two defaults (and the demote error can't be lost).
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if isDefault {
		if _, err := tx.Exec("UPDATE accounts SET is_default = 0 WHERE username = ?", username); err != nil {
			return nil, err
		}
	} else {
		var count int
		if err := tx.QueryRow("SELECT COUNT(1) FROM accounts WHERE username = ?", username).Scan(&count); err != nil {
			return nil, err
		}
		if count == 0 {
			isDefault = true
		}
	}

	now := s.now(username)
	isDefInt := 0
	if isDefault {
		isDefInt = 1
	}

	res, err := tx.Exec(
		"INSERT INTO accounts (username, name, type, currency, initial_balance, color, icon, is_default, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		username, name, accType, currency, initialBalance, color, icon, isDefInt, now,
	)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	id, _ := res.LastInsertId()
	acc := &Account{
		ID:             int(id),
		Username:       username,
		Name:           name,
		Type:           accType,
		Currency:       currency,
		InitialBalance: initialBalance,
		CurrentBalance: initialBalance,
		Color:          color,
		Icon:           icon,
		IsDefault:      isDefault,
		TxCount:        0,
		CreatedAt:      now,
	}
	return acc, nil
}

func (s *DBStore) UpdateAccount(id int, username, name, accType, currency, color, icon string, initialBalance float64, isDefault bool) (*Account, error) {
	// Same guard as CreateAccount: finite and capped, negatives allowed.
	if !validMoney(initialBalance) {
		return nil, fmt.Errorf("invalid initial balance")
	}
	icon, color = sanitizeIcon(icon), sanitizeColor(color)

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("account name is required")
	}
	accType = strings.TrimSpace(accType)
	if accType == "" {
		accType = "bank"
	}
	if color == "" {
		color = "#3B82F6"
	}

	// Demote others + update in one transaction with errors checked, so a
	// failed update can't strip every default (and concurrent updates can't
	// leave two).
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	isDefInt := 0
	if isDefault {
		isDefInt = 1
		if _, err := tx.Exec("UPDATE accounts SET is_default = 0 WHERE username = ?", username); err != nil {
			return nil, err
		}
	}

	res, err := tx.Exec(
		"UPDATE accounts SET name = ?, type = ?, currency = ?, initial_balance = ?, color = ?, icon = ?, is_default = ? WHERE id = ? AND username = ?",
		name, accType, currency, initialBalance, color, icon, isDefInt, id, username,
	)
	if err != nil {
		return nil, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, fmt.Errorf("account not found")
	}

	var acc Account
	if err := tx.QueryRow("SELECT id, username, name, type, currency, initial_balance, color, icon, is_default, created_at FROM accounts WHERE id = ? AND username = ?", id, username).
		Scan(&acc.ID, &acc.Username, &acc.Name, &acc.Type, &acc.Currency, &acc.InitialBalance, &acc.Color, &acc.Icon, &acc.IsDefault, &acc.CreatedAt); err != nil {
		return nil, err
	}

	return &acc, tx.Commit()
}

// DeleteAccount removes a wallet and moves everything that makes up its balance
// (starting balance, transactions and transfers) to another of the user's
// wallets, so the user's total does not change. Without a destination it uses
// the default wallet, or the oldest one when the default is being deleted.
func (s *DBStore) DeleteAccount(id int, username string, reassignToAccountID int) (bool, error) {

	var count int
	_ = s.db.QueryRow("SELECT COUNT(1) FROM accounts WHERE username = ?", username).Scan(&count)
	if count <= 1 {
		return false, fmt.Errorf("cannot delete your only account")
	}

	var isDefault bool
	err := s.db.QueryRow("SELECT is_default FROM accounts WHERE id = ? AND username = ?", id, username).Scan(&isDefault)
	if err != nil {
		return false, fmt.Errorf("account not found")
	}

	if reassignToAccountID <= 0 || reassignToAccountID == id {
		if err := s.db.QueryRow("SELECT id FROM accounts WHERE username = ? AND id != ? ORDER BY is_default DESC, id ASC LIMIT 1", username, id).Scan(&reassignToAccountID); err != nil {
			return false, err
		}
	} else if err := s.checkAccountOwnership(username, reassignToAccountID); err != nil {
		return false, err
	}

	// All steps run in one transaction: transactions must be reassigned and
	// transfers cleaned up only if the account delete actually succeeds,
	// otherwise a partial failure leaves orphaned/lost references.
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	if isDefault {
		if _, err := tx.Exec("UPDATE accounts SET is_default = 1 WHERE id = ? AND username = ?", reassignToAccountID, username); err != nil {
			return false, err
		}
	}

	// Reassign transactions
	if _, err := tx.Exec("UPDATE transactions SET account_id = ? WHERE username = ? AND account_id = ?", reassignToAccountID, username, id); err != nil {
		return false, err
	}

	// Move the starting balance
	if _, err := tx.Exec("UPDATE accounts SET initial_balance = initial_balance + (SELECT initial_balance FROM accounts WHERE id = ? AND username = ?) WHERE id = ? AND username = ?", id, username, reassignToAccountID, username); err != nil {
		return false, err
	}

	// Repoint transfers. Those between the two wallets now start and end in the
	// same place, so they no longer move anything and are dropped.
	if _, err := tx.Exec("UPDATE account_transfers SET from_account_id = ? WHERE username = ? AND from_account_id = ?", reassignToAccountID, username, id); err != nil {
		return false, err
	}
	if _, err := tx.Exec("UPDATE account_transfers SET to_account_id = ? WHERE username = ? AND to_account_id = ?", reassignToAccountID, username, id); err != nil {
		return false, err
	}
	if _, err := tx.Exec("DELETE FROM account_transfers WHERE username = ? AND from_account_id = to_account_id", username); err != nil {
		return false, err
	}

	res, err := tx.Exec("DELETE FROM accounts WHERE id = ? AND username = ?", id, username)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	return true, tx.Commit()
}

func (s *DBStore) SetDefaultAccount(id int, username string) error {

	var exists int
	err := s.db.QueryRow("SELECT COUNT(1) FROM accounts WHERE id = ? AND username = ?", id, username).Scan(&exists)
	if err != nil || exists == 0 {
		return fmt.Errorf("account not found")
	}

	// Both updates in one transaction with errors checked: if the clear
	// succeeds and the set fails (or the process dies between them), the user
	// is left with no default account.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec("UPDATE accounts SET is_default = 0 WHERE username = ?", username); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE accounts SET is_default = 1 WHERE id = ? AND username = ?", id, username); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *DBStore) CreateAccountTransfer(username string, fromID, toID int, amount float64, note string, optDate ...time.Time) (*AccountTransfer, error) {

	if fromID == toID {
		return nil, fmt.Errorf("source and destination accounts cannot be the same")
	}
	if !validPositiveMoney(amount) {
		return nil, fmt.Errorf("transfer amount must be greater than zero")
	}

	var fromName, fromIcon string
	err := s.db.QueryRow("SELECT name, icon FROM accounts WHERE id = ? AND username = ?", fromID, username).Scan(&fromName, &fromIcon)
	if err != nil {
		return nil, fmt.Errorf("source account not found")
	}

	var toName, toIcon string
	err = s.db.QueryRow("SELECT name, icon FROM accounts WHERE id = ? AND username = ?", toID, username).Scan(&toName, &toIcon)
	if err != nil {
		return nil, fmt.Errorf("destination account not found")
	}

	txDate := s.now(username)
	if len(optDate) > 0 && !optDate[0].IsZero() {
		txDate = optDate[0]
	}
	now := s.now(username)

	res, err := s.db.Exec(
		"INSERT INTO account_transfers (username, from_account_id, to_account_id, amount, note, date, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		username, fromID, toID, amount, strings.TrimSpace(note), txDate, now,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()

	return &AccountTransfer{
		ID:              int(id),
		Username:        username,
		FromAccountID:   fromID,
		FromAccountName: fromName,
		FromAccountIcon: fromIcon,
		ToAccountID:     toID,
		ToAccountName:   toName,
		ToAccountIcon:   toIcon,
		Amount:          amount,
		Note:            note,
		Date:            txDate,
		CreatedAt:       now,
	}, nil
}

func (s *DBStore) GetAccountTransfers(username string, limit int) ([]AccountTransfer, error) {

	if limit <= 0 {
		limit = 50
	}

	rows, err := s.db.Query(
		`SELECT t.id, t.username, t.from_account_id, COALESCE(fa.name, 'Unknown'), COALESCE(fa.icon, ''),
                t.to_account_id, COALESCE(ta.name, 'Unknown'), COALESCE(ta.icon, ''),
                t.amount, COALESCE(t.note, ''), t.date, t.created_at
         FROM account_transfers t
         LEFT JOIN accounts fa ON fa.id = t.from_account_id AND fa.username = t.username
         LEFT JOIN accounts ta ON ta.id = t.to_account_id AND ta.username = t.username
         WHERE t.username = ?
         ORDER BY t.date DESC, t.id DESC
         LIMIT ?`,
		username, limit,
	)
	if err != nil {
		return []AccountTransfer{}, err
	}
	defer rows.Close()

	var transfers []AccountTransfer
	for rows.Next() {
		var tr AccountTransfer
		if err := rows.Scan(&tr.ID, &tr.Username, &tr.FromAccountID, &tr.FromAccountName, &tr.FromAccountIcon,
			&tr.ToAccountID, &tr.ToAccountName, &tr.ToAccountIcon, &tr.Amount, &tr.Note, &tr.Date, &tr.CreatedAt); err != nil {
			continue
		}
		transfers = append(transfers, tr)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if transfers == nil {
		transfers = []AccountTransfer{}
	}
	return transfers, nil
}

// ─── Step 6: Smart Budgeting Rules (50/30/20 Rule, Envelope Budgeting, Dynamic Spending Alerts) ───

type BudgetEnvelope struct {
	Category       string  `json:"category"`
	CategoryLabel  string  `json:"category_label"`
	Icon           string  `json:"icon"`
	Color          string  `json:"color"`
	Bucket         string  `json:"bucket"` // "needs", "wants", "savings"
	MonthlyLimit   float64 `json:"monthly_limit"`
	Spent          float64 `json:"spent"`
	Remaining      float64 `json:"remaining"`
	PercentUsed    float64 `json:"percent_used"`
	DailyBudget    float64 `json:"daily_budget"`    // MonthlyLimit / DaysInMonth
	DailySpentAvg  float64 `json:"daily_spent_avg"` // Spent / DayOfMonth
	ProjectedSpend float64 `json:"projected_spend"` // DailySpentAvg * DaysInMonth
	PacePercent    float64 `json:"pace_percent"`    // (ProjectedSpend / MonthlyLimit) * 100
	PaceStatus     string  `json:"pace_status"`     // "on_track", "caution", "warning", "exceeded", "unbudgeted"
	PaceMessage    string  `json:"pace_message"`
}

type Rule503020Bucket struct {
	Name           string   `json:"name"`           // "Needs", "Wants", "Savings"
	Key            string   `json:"key"`            // "needs", "wants", "savings"
	TargetPercent  float64  `json:"target_percent"` // 50, 30, 20
	TargetAmount   float64  `json:"target_amount"`  // Income * (TargetPercent / 100)
	ActualSpent    float64  `json:"actual_spent"`
	ActualPercent  float64  `json:"actual_percent"`  // (ActualSpent / Income) * 100
	VarianceAmount float64  `json:"variance_amount"` // TargetAmount - ActualSpent (positive = safe/under budget)
	Status         string   `json:"status"`          // "on_track", "caution", "over"
	Categories     []string `json:"categories"`
}

type SpendingAlert struct {
	Type     string  `json:"type"` // "danger", "warning", "caution", "info", "success"
	Title    string  `json:"title"`
	Message  string  `json:"message"`
	Category string  `json:"category,omitempty"`
	Pace     float64 `json:"pace,omitempty"`
}

type SmartBudgetReport struct {
	CurrentMonth         string             `json:"current_month"`
	DayOfMonth           int                `json:"day_of_month"`
	DaysInMonth          int                `json:"days_in_month"`
	DaysRemaining        int                `json:"days_remaining"`
	MonthProgressPct     float64            `json:"month_progress_pct"`
	MonthlyIncome        float64            `json:"monthly_income"`
	IncomeSource         string             `json:"income_source"` // "current_month", "average", "none"
	TotalExpense         float64            `json:"total_expense"`
	TotalBudgetLimit     float64            `json:"total_budget_limit"`
	TotalBudgetSpent     float64            `json:"total_budget_spent"`
	TotalBudgetRemaining float64            `json:"total_budget_remaining"`
	BudgetProgressPct    float64            `json:"budget_progress_pct"`
	OverallPaceStatus    string             `json:"overall_pace_status"` // "on_track", "caution", "warning", "exceeded"
	Rule503020           []Rule503020Bucket `json:"rule_50_30_20"`
	Envelopes            []BudgetEnvelope   `json:"envelopes"`
	Alerts               []SpendingAlert    `json:"alerts"`
	Currency             string             `json:"currency"`
}

// ClassifyCategoryBucket classifies any category slug/name into Needs (50%), Wants (30%), or Savings (20%).
func ClassifyCategoryBucket(category string) string {
	c := strings.ToLower(strings.TrimSpace(category))
	switch c {
	case "savings", "investment", "investments", "debt", "debt repayment", "crypto", "emergency fund", "vault", "pension", "retirement":
		return "savings"
	case "housing", "rent", "mortgage", "utilities", "bills", "food", "groceries", "supermarket",
		"transport", "transportation", "fuel", "gas", "car", "healthcare", "health", "medical", "pharmacy", "doctor",
		"education", "school", "tuition", "insurance":
		return "needs"
	case "entertainment", "shopping", "personal", "personal care", "dining", "restaurant", "takeout", "travel", "vacation",
		"hobbies", "gifts", "subscriptions", "other", "general", "leisure":
		return "wants"
	}

	// Keyword heuristics for custom user categories
	if strings.Contains(c, "sav") || strings.Contains(c, "invest") || strings.Contains(c, "debt") || strings.Contains(c, "fund") || strings.Contains(c, "crypto") {
		return "savings"
	}
	if strings.Contains(c, "rent") || strings.Contains(c, "hous") || strings.Contains(c, "util") || strings.Contains(c, "bill") ||
		strings.Contains(c, "food") || strings.Contains(c, "grocer") || strings.Contains(c, "trans") || strings.Contains(c, "fuel") ||
		strings.Contains(c, "health") || strings.Contains(c, "medic") || strings.Contains(c, "educat") || strings.Contains(c, "insur") {
		return "needs"
	}
	return "wants"
}

// GetSmartBudgetReport aggregates envelope limits, burn rate pace, 50/30/20 rule breakdown, and proactive spending alerts.
func (s *DBStore) GetSmartBudgetReport(username string) (*SmartBudgetReport, error) {
	currency := s.GetCurrency(username)
	if currency == "" {
		currency = "₦"
	}

	now := s.now(username)
	firstOfNextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, now.Location())
	lastOfThisMonth := firstOfNextMonth.Add(-time.Nanosecond)
	daysInMonth := lastOfThisMonth.Day()
	dayOfMonth := now.Day()
	if dayOfMonth < 1 {
		dayOfMonth = 1
	}
	daysRemaining := daysInMonth - dayOfMonth
	if daysRemaining < 0 {
		daysRemaining = 0
	}
	monthProgressPct := math.Round((float64(dayOfMonth)/float64(daysInMonth))*1000) / 10

	// 1. Fetch transactions
	txs, err := s.GetTransactions(username)
	if err != nil {
		return nil, err
	}

	var thisMonthIncome, thisMonthExpense float64
	var pastIncomeSum float64
	var pastIncomeMonths int
	categorySpent := make(map[string]float64)

	// Past 3 months tracking for baseline
	monthIncomes := make(map[string]float64)

	for _, t := range withoutTransfers(txs) {
		isThisMonth := t.Date.Year() == now.Year() && t.Date.Month() == now.Month()
		mKey := fmt.Sprintf("%04d-%02d", t.Date.Year(), t.Date.Month())

		if t.Type == "income" {
			monthIncomes[mKey] += t.Amount
			if isThisMonth {
				thisMonthIncome += t.Amount
			}
		} else if t.Type == "expense" && isThisMonth {
			thisMonthExpense += t.Amount
			categorySpent[t.Category] += t.Amount
		}
	}

	// Money set aside in goals fills the savings budget without being spending.
	goalSaved := 0.0
	for _, t := range txs {
		if t.GoalID > 0 && t.Date.Year() == now.Year() && t.Date.Month() == now.Month() {
			if t.Type == "expense" {
				goalSaved += t.Amount
			} else {
				goalSaved -= t.Amount
			}
		}
	}

	for k, v := range monthIncomes {
		if k != fmt.Sprintf("%04d-%02d", now.Year(), now.Month()) {
			pastIncomeSum += v
			pastIncomeMonths++
		}
	}

	effectiveIncome := thisMonthIncome
	incomeSource := "current_month"
	if effectiveIncome <= 0 {
		if pastIncomeMonths > 0 {
			effectiveIncome = pastIncomeSum / float64(pastIncomeMonths)
			incomeSource = "average"
		} else {
			// Nothing recorded yet. Guessing an income would make every target wrong.
			effectiveIncome = 0
			incomeSource = "none"
		}
	}

	// 2. Fetch category budgets and category metadata
	budgets, _ := s.GetBudgets(username)
	if budgets == nil {
		budgets = make(map[string]float64)
	}
	categories, _ := s.GetCategories(username)

	catMetaMap := make(map[string]Category)
	for _, c := range categories {
		catMetaMap[strings.ToLower(c.Slug)] = c
		catMetaMap[strings.ToLower(c.Name)] = c
	}

	// Collect unique categories with budgets or spending
	catSet := make(map[string]bool)
	for k := range budgets {
		catSet[k] = true
	}
	for k := range categorySpent {
		catSet[k] = true
	}

	var envelopes []BudgetEnvelope
	var totalBudgetLimit, totalBudgetSpent float64

	for catKey := range catSet {
		limit := budgets[catKey]
		spent := categorySpent[catKey]
		if catKey == "savings" && goalSaved > 0 {
			spent += goalSaved
		}
		bucket := ClassifyCategoryBucket(catKey)

		if limit > 0 {
			totalBudgetLimit += limit
			totalBudgetSpent += spent
		}

		remaining := limit - spent
		var pctUsed float64
		if limit > 0 {
			pctUsed = math.Round((spent/limit)*1000) / 10
		}

		dailyBudget := 0.0
		if limit > 0 {
			dailyBudget = math.Round((limit/float64(daysInMonth))*100) / 100
		}

		dailySpentAvg := math.Round((spent/float64(dayOfMonth))*100) / 100
		projectedSpend := math.Round((dailySpentAvg*float64(daysInMonth))*100) / 100

		pacePercent := 0.0
		if limit > 0 {
			pacePercent = math.Round((projectedSpend/limit)*1000) / 10
		}

		var paceStatus, paceMsg string
		if limit <= 0 {
			paceStatus = "unbudgeted"
			paceMsg = "No monthly limit set"
		} else if spent > limit {
			paceStatus = "exceeded"
			paceMsg = fmt.Sprintf("Exceeded limit by %s", formatMoney(spent-limit, currency))
		} else if pacePercent > 115 && dayOfMonth >= 2 {
			paceStatus = "warning"
			paceMsg = fmt.Sprintf("Projected to overshoot by %s (+%.0f%%)", formatMoney(projectedSpend-limit, currency), pacePercent-100)
		} else if pctUsed >= 80 {
			paceStatus = "caution"
			paceMsg = fmt.Sprintf("%s remaining (%d days left)", formatMoney(remaining, currency), daysRemaining)
		} else {
			paceStatus = "on_track"
			dailyRemaining := 0.0
			if daysRemaining > 0 {
				dailyRemaining = remaining / float64(daysRemaining)
			}
			paceMsg = fmt.Sprintf("On track (%s/day remaining)", formatMoney(dailyRemaining, currency))
		}

		// Icon and display label
		catLabel := catKey
		catIcon := ""
		catColor := "#64748B"
		if meta, ok := catMetaMap[strings.ToLower(catKey)]; ok {
			catLabel = meta.Name
			if meta.Color != "" {
				catColor = meta.Color
			}
		} else {
			// standard fallback
			switch strings.ToLower(catKey) {
			case "food":
				catLabel = "Food & Dining"
				catColor = "#F59E0B"
			case "transport":
				catLabel = "Transportation"
				catColor = "#3B82F6"
			case "housing":
				catLabel = "Housing & Utilities"
				catColor = "#8B5CF6"
			case "entertainment":
				catLabel = "Entertainment"
				catColor = "#EC4899"
			case "shopping":
				catLabel = "Shopping & Retail"
				catColor = "#10B981"
			case "healthcare":
				catLabel = "Healthcare & Medical"
				catColor = "#EF4444"
			case "bills":
				catLabel = "Bills & Subscriptions"
				catColor = "#06B6D4"
			case "personal":
				catLabel = "Personal Care"
				catColor = "#F43F5E"
			case "savings":
				catLabel = "Savings & Vaults"
				catColor = "#14B8A6"
			}
		}

		envelopes = append(envelopes, BudgetEnvelope{
			Category:       catKey,
			CategoryLabel:  catLabel,
			Icon:           catIcon,
			Color:          catColor,
			Bucket:         bucket,
			MonthlyLimit:   limit,
			Spent:          spent,
			Remaining:      remaining,
			PercentUsed:    pctUsed,
			DailyBudget:    dailyBudget,
			DailySpentAvg:  dailySpentAvg,
			ProjectedSpend: projectedSpend,
			PacePercent:    pacePercent,
			PaceStatus:     paceStatus,
			PaceMessage:    paceMsg,
		})
	}

	// Sort envelopes: exceeded first, warning, caution, on_track, unbudgeted
	statusOrder := map[string]int{
		"exceeded":   1,
		"warning":    2,
		"caution":    3,
		"on_track":   4,
		"unbudgeted": 5,
	}
	sort.Slice(envelopes, func(i, j int) bool {
		oI := statusOrder[envelopes[i].PaceStatus]
		oJ := statusOrder[envelopes[j].PaceStatus]
		if oI != oJ {
			return oI < oJ
		}
		return envelopes[i].PercentUsed > envelopes[j].PercentUsed
	})

	totalBudgetRemaining := totalBudgetLimit - totalBudgetSpent
	var budgetProgressPct float64
	if totalBudgetLimit > 0 {
		budgetProgressPct = math.Round((totalBudgetSpent/totalBudgetLimit)*1000) / 10
	}

	overallPaceStatus := "on_track"
	if totalBudgetLimit > 0 {
		if totalBudgetSpent > totalBudgetLimit {
			overallPaceStatus = "exceeded"
		} else if budgetProgressPct > monthProgressPct+15 {
			overallPaceStatus = "warning"
		} else if budgetProgressPct > monthProgressPct+5 {
			overallPaceStatus = "caution"
		}
	}

	// 3. 50/30/20 Rule Breakdown
	targetNeeds := math.Round(effectiveIncome * 0.50)
	targetWants := math.Round(effectiveIncome * 0.30)
	targetSavings := math.Round(effectiveIncome * 0.20)

	var actualNeeds, actualWants, actualSavingsSpent float64
	var needsCats, wantsCats, savingsCats []string

	for catKey, spent := range categorySpent {
		bucket := ClassifyCategoryBucket(catKey)
		switch bucket {
		case "needs":
			actualNeeds += spent
			needsCats = append(needsCats, catKey)
		case "wants":
			actualWants += spent
			wantsCats = append(wantsCats, catKey)
		case "savings":
			actualSavingsSpent += spent
			savingsCats = append(savingsCats, catKey)
		}
	}

	// If net surplus exists (income > expense), unspent funds count towards retained savings
	surplusSavings := 0.0
	if thisMonthIncome > thisMonthExpense {
		surplusSavings = thisMonthIncome - thisMonthExpense
	}
	totalActualSavings := actualSavingsSpent + surplusSavings

	calcPct := func(val float64) float64 {
		if effectiveIncome <= 0 {
			return 0
		}
		return math.Round((val/effectiveIncome)*1000) / 10
	}

	determineStatus := func(spent, target float64, isSavings bool) string {
		if effectiveIncome <= 0 {
			return "on_track" // no target to compare with yet
		}
		if isSavings {
			if spent >= target {
				return "on_track"
			} else if spent >= target*0.7 {
				return "caution"
			}
			return "over" // below target
		}
		if spent > target {
			return "over"
		} else if spent > target*0.85 {
			return "caution"
		}
		return "on_track"
	}

	rule503020 := []Rule503020Bucket{
		{
			Name:           "Needs (50%)",
			Key:            "needs",
			TargetPercent:  50,
			TargetAmount:   targetNeeds,
			ActualSpent:    actualNeeds,
			ActualPercent:  calcPct(actualNeeds),
			VarianceAmount: targetNeeds - actualNeeds,
			Status:         determineStatus(actualNeeds, targetNeeds, false),
			Categories:     needsCats,
		},
		{
			Name:           "Wants (30%)",
			Key:            "wants",
			TargetPercent:  30,
			TargetAmount:   targetWants,
			ActualSpent:    actualWants,
			ActualPercent:  calcPct(actualWants),
			VarianceAmount: targetWants - actualWants,
			Status:         determineStatus(actualWants, targetWants, false),
			Categories:     wantsCats,
		},
		{
			Name:           "Savings & Debt (20%)",
			Key:            "savings",
			TargetPercent:  20,
			TargetAmount:   targetSavings,
			ActualSpent:    totalActualSavings,
			ActualPercent:  calcPct(totalActualSavings),
			VarianceAmount: totalActualSavings - targetSavings,
			Status:         determineStatus(totalActualSavings, targetSavings, true),
			Categories:     savingsCats,
		},
	}

	// 4. Dynamic Spending Alerts
	var alerts []SpendingAlert

	for _, env := range envelopes {
		switch env.PaceStatus {
		case "exceeded":
			alerts = append(alerts, SpendingAlert{
				Type:     "danger",
				Title:    fmt.Sprintf("%s Envelope Exceeded!", env.CategoryLabel),
				Message:  fmt.Sprintf("You have spent %s, exceeding your %s monthly limit by %s.", formatMoney(env.Spent, currency), formatMoney(env.MonthlyLimit, currency), formatMoney(env.Spent-env.MonthlyLimit, currency)),
				Category: env.Category,
				Pace:     env.PacePercent,
			})
		case "warning":
			alerts = append(alerts, SpendingAlert{
				Type:     "warning",
				Title:    fmt.Sprintf("%s Burning Faster Than Normal", env.CategoryLabel),
				Message:  fmt.Sprintf("Current burn rate is pacing at %.0f%% of monthly envelope. Projected month-end spend is %s.", env.PacePercent, formatMoney(env.ProjectedSpend, currency)),
				Category: env.Category,
				Pace:     env.PacePercent,
			})
		}
	}

	if calcPct(actualWants) > 35 {
		alerts = append(alerts, SpendingAlert{
			Type:    "warning",
			Title:   "50/30/20 Wants Exceeded",
			Message: fmt.Sprintf("Lifestyle & non-essential spending is currently taking up %.1f%% of your monthly income (target: 30%% max).", calcPct(actualWants)),
		})
	}

	if calcPct(actualNeeds) > 55 {
		alerts = append(alerts, SpendingAlert{
			Type:    "danger",
			Title:   "Essential Needs Above 50%",
			Message: fmt.Sprintf("Essential living expenses are currently consuming %.1f%% of your monthly income (target: 50%%).", calcPct(actualNeeds)),
		})
	}

	if calcPct(totalActualSavings) >= 20 {
		alerts = append(alerts, SpendingAlert{
			Type:    "success",
			Title:   "50/30/20 Savings Goal Achieved!",
			Message: fmt.Sprintf("Fantastic discipline! You have allocated or retained %.1f%% of income into savings & debt payoff this month.", calcPct(totalActualSavings)),
		})
	}

	if len(alerts) == 0 {
		alerts = append(alerts, SpendingAlert{
			Type:    "info",
			Title:   "Budgets On Track",
			Message: "All spending envelopes are pacing normally within current month parameters.",
		})
	}

	return &SmartBudgetReport{
		CurrentMonth:         now.Format("January 2006"),
		DayOfMonth:           dayOfMonth,
		DaysInMonth:          daysInMonth,
		DaysRemaining:        daysRemaining,
		MonthProgressPct:     monthProgressPct,
		MonthlyIncome:        effectiveIncome,
		IncomeSource:         incomeSource,
		TotalExpense:         thisMonthExpense,
		TotalBudgetLimit:     totalBudgetLimit,
		TotalBudgetSpent:     totalBudgetSpent,
		TotalBudgetRemaining: totalBudgetRemaining,
		BudgetProgressPct:    budgetProgressPct,
		OverallPaceStatus:    overallPaceStatus,
		Rule503020:           rule503020,
		Envelopes:            envelopes,
		Alerts:               alerts,
		Currency:             currency,
	}, nil
}

// Apply503020AutoBudget automatically sets category budget caps based on 50/30/20 distribution of monthly income.
// budgetStep is the rounding used for suggested budgets: coarse enough to look
// tidy, fine enough that a small income never rounds a category down to nothing.
func budgetStep(income float64) float64 {
	switch {
	case income >= 100000:
		return 500
	case income >= 10000:
		return 50
	case income >= 1000:
		return 5
	case income >= 100:
		return 1
	}
	return 0.01
}

var errIncomeNeeded = errors.New("enter your monthly income first")

func (s *DBStore) Apply503020AutoBudget(username string, baseIncome ...float64) (map[string]float64, error) {
	income := 0.0
	if len(baseIncome) > 0 && baseIncome[0] > 0 {
		income = baseIncome[0]
	} else {
		rep, err := s.GetSmartBudgetReport(username)
		if err != nil {
			return nil, err
		}
		income = rep.MonthlyIncome
	}
	if !validPositiveMoney(income) {
		return nil, errIncomeNeeded
	}

	needsTarget := income * 0.50
	wantsTarget := income * 0.30
	savingsTarget := income * 0.20

	step := budgetStep(income)
	round := func(val float64) float64 {
		return math.Round(math.Round(val/step)*step*100) / 100
	}

	autoAllocations := map[string]float64{
		"food":          round(needsTarget * 0.40),
		"housing":       round(needsTarget * 0.35),
		"transport":     round(needsTarget * 0.15),
		"bills":         round(needsTarget * 0.10),
		"shopping":      round(wantsTarget * 0.40),
		"entertainment": round(wantsTarget * 0.35),
		"personal":      round(wantsTarget * 0.25),
		"savings":       round(savingsTarget),
	}

	// All or nothing, so a failure can't leave a mix of old and new budgets.
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for cat, limit := range autoAllocations {
		if limit <= 0 {
			continue
		}
		if _, err := tx.Exec(`
			INSERT INTO budgets (username, category, monthly_limit) VALUES (?, ?, ?)
			ON CONFLICT(username, category) DO UPDATE SET monthly_limit = excluded.monthly_limit
		`, username, cat, limit); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return s.GetBudgets(username)
}

// ─── Split Expenses & Settlement Calculator Methods ─────────────────────────

type SplitExpense struct {
	ID           int                `json:"id"`
	Username     string             `json:"username"`
	Title        string             `json:"title"`
	TotalAmount  float64            `json:"total_amount"`
	PayerName    string             `json:"payer_name"`
	PayerIsUser  bool               `json:"payer_is_user"`
	Category     string             `json:"category"`
	Date         time.Time          `json:"date"`
	DateFmt      string             `json:"date_fmt"`
	SplitType    string             `json:"split_type"` // "equal", "exact", "percent"
	Note         string             `json:"note"`
	CreatedAt    time.Time          `json:"created_at"`
	Participants []SplitParticipant `json:"participants"`
	UserShare    float64            `json:"user_share"`
	SettledCount int                `json:"settled_count"`
	TotalCount   int                `json:"total_count"`
	IsSettled    bool               `json:"is_settled"`
}

type SplitParticipant struct {
	ID          int     `json:"id"`
	SplitID     int     `json:"split_id"`
	Username    string  `json:"username"`
	Name        string  `json:"name"`
	ShareAmount float64 `json:"share_amount"`
	IsUser      bool    `json:"is_user"`
	DebtID      *int    `json:"debt_id,omitempty"`
	Status      string  `json:"status"` // "pending", "settled"
}

type SplitParticipantInput struct {
	Name        string  `json:"name"`
	ShareAmount float64 `json:"share_amount"`
	IsUser      bool    `json:"is_user"`
}

type ContactSettlement struct {
	ContactName string  `json:"contact_name"`
	TheyOweYou  float64 `json:"they_owe_you"` // Total unpaid debts where type = 'owing_me'
	YouOweThem  float64 `json:"you_owe_them"` // Total unpaid debts where type = 'i_owe'
	NetAmount   float64 `json:"net_amount"`   // TheyOweYou - YouOweThem
	Status      string  `json:"status"`       // "they_owe", "you_owe", "even"
	ActiveDebts []Debt  `json:"active_debts"`
	DebtIDs     []int   `json:"debt_ids"`
}

type SettlementOverview struct {
	Contacts           []ContactSettlement `json:"contacts"`
	TotalReceivableNet float64             `json:"total_receivable_net"`
	TotalPayableNet    float64             `json:"total_payable_net"`
	OverallNet         float64             `json:"overall_net"`
	ContactsCount      int                 `json:"contacts_count"`
}

type SettlementResult struct {
	ContactName  string  `json:"contact_name"`
	Mode         string  `json:"mode"`
	OffsetAmount float64 `json:"offset_amount"`
	NetSettled   float64 `json:"net_settled"`
	Message      string  `json:"message"`
}

func (s *DBStore) CreateSplitExpense(
	username, title, category, note string,
	totalAmount float64,
	date time.Time,
	payerName string,
	payerIsUser bool,
	splitType string,
	participants []SplitParticipantInput,
	logTx bool,
	accountID int,
) (*SplitExpense, error) {
	if err := s.checkAccountOwnership(username, accountID); err != nil {
		return nil, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	username = strings.TrimSpace(username)
	title = strings.TrimSpace(title)
	if username == "" || title == "" {
		return nil, fmt.Errorf("title is required")
	}
	if !validPositiveMoney(totalAmount) {
		return nil, fmt.Errorf("total amount must be greater than zero")
	}
	if len(participants) < 2 {
		return nil, fmt.Errorf("at least 2 participants are required to split an expense")
	}

	var sumShares float64
	hasUser := false
	for i, p := range participants {
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			return nil, fmt.Errorf("all participants must have a name")
		}
		if !validMoney(p.ShareAmount) || p.ShareAmount < 0 {
			return nil, fmt.Errorf("participant share cannot be negative")
		}
		sumShares += p.ShareAmount
		if p.IsUser || strings.EqualFold(p.Name, "you") || strings.EqualFold(p.Name, username) {
			participants[i].IsUser = true
			participants[i].Name = "You"
			hasUser = true
		}
	}

	if !hasUser {
		for i, p := range participants {
			if strings.EqualFold(p.Name, "you") {
				participants[i].IsUser = true
				hasUser = true
				break
			}
		}
	}

	if math.Abs(sumShares-totalAmount) > 0.08 {
		return nil, fmt.Errorf("sum of participant shares (%.2f) does not match total amount (%.2f)", sumShares, totalAmount)
	}

	payerName = strings.TrimSpace(payerName)
	if payerName == "" || strings.EqualFold(payerName, "you") || strings.EqualFold(payerName, username) {
		payerName = "You"
		payerIsUser = true
	}

	if splitType == "" {
		splitType = "equal"
	}
	if category == "" {
		category = "General"
	}
	if date.IsZero() {
		date = s.now(username)
	}

	payerIsUserInt := 0
	if payerIsUser {
		payerIsUserInt = 1
	}

	createdAt := s.now(username)
	res, err := tx.Exec(
		"INSERT INTO splits (username, title, total_amount, payer_name, payer_is_user, category, date, split_type, note, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		username, title, totalAmount, payerName, payerIsUserInt, category, date, splitType, note, createdAt,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create split: %w", err)
	}

	splitID64, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	splitID := int(splitID64)

	var userShare float64
	for _, p := range participants {
		if p.IsUser {
			userShare = p.ShareAmount
		}
	}

	// Insert participants and corresponding IOUs/Debts
	for _, p := range participants {
		isUserInt := 0
		if p.IsUser {
			isUserInt = 1
		}

		var debtID *int
		if payerIsUser && !p.IsUser && p.ShareAmount > 0 {
			resD, errD := tx.Exec(
				"INSERT INTO debts (username, person_name, amount, amount_paid, type, due_date, note, status, created_at, split_id) VALUES (?, ?, ?, 0, 'owing_me', NULL, ?, 'unpaid', ?, ?)",
				username, p.Name, p.ShareAmount, "Split: "+title, createdAt, splitID,
			)
			if errD != nil {
				return nil, errD
			}
			dID64, err := resD.LastInsertId()
			if err != nil {
				return nil, err
			}
			dID := int(dID64)
			debtID = &dID
		} else if !payerIsUser && p.IsUser && p.ShareAmount > 0 {
			resD, errD := tx.Exec(
				"INSERT INTO debts (username, person_name, amount, amount_paid, type, due_date, note, status, created_at, split_id) VALUES (?, ?, ?, 0, 'i_owe', NULL, ?, 'unpaid', ?, ?)",
				username, payerName, p.ShareAmount, fmt.Sprintf("Split: %s (paid by %s)", title, payerName), createdAt, splitID,
			)
			if errD != nil {
				return nil, errD
			}
			dID64, err := resD.LastInsertId()
			if err != nil {
				return nil, err
			}
			dID := int(dID64)
			debtID = &dID
		}

		_, err = tx.Exec(
			"INSERT INTO split_participants (split_id, username, name, share_amount, is_user, debt_id, status) VALUES (?, ?, ?, ?, ?, ?, 'pending')",
			splitID, username, p.Name, p.ShareAmount, isUserInt, debtID,
		)
		if err != nil {
			return nil, err
		}
	}

	// Log transaction if requested
	if logTx && payerIsUser && userShare > 0 {
		txNote := fmt.Sprintf("Split: %s (Your share)", title)
		_, err = tx.Exec(
			"INSERT INTO transactions (username, amount, category, note, date, type, tags, account_id) VALUES (?, ?, ?, ?, ?, 'expense', 'split', ?)",
			username, userShare, category, txNote, date, accountID,
		)
		if err != nil {
			return nil, err
		}
	}

	// The user paid the whole bill, so the other shares left their wallet too.
	// They are lent, not spent: the repayments bring them back.
	if lent := totalAmount - userShare; logTx && payerIsUser && lent > 0.005 {
		_, err = tx.Exec(
			"INSERT INTO transactions (username, amount, category, note, date, type, tags, account_id, is_transfer) VALUES (?, ?, 'Money Lent', ?, ?, 'expense', 'split', ?, 1)",
			username, lent, fmt.Sprintf("Split: %s (Paid for others)", title), date, accountID,
		)
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.getSplitByIDLocked(splitID, username)
}

func (s *DBStore) GetSplits(username string) ([]SplitExpense, error) {

	rows, err := s.db.Query(
		"SELECT id, username, title, total_amount, payer_name, payer_is_user, category, date, split_type, note, created_at FROM splits WHERE username = ? ORDER BY date DESC, id DESC",
		username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var splits []SplitExpense
	for rows.Next() {
		var sp SplitExpense
		var payerIsUserInt int
		if err := rows.Scan(&sp.ID, &sp.Username, &sp.Title, &sp.TotalAmount, &sp.PayerName, &payerIsUserInt, &sp.Category, &sp.Date, &sp.SplitType, &sp.Note, &sp.CreatedAt); err != nil {
			log.Printf("scan split error: %v", err)
			continue
		}
		sp.PayerIsUser = (payerIsUserInt == 1)
		sp.DateFmt = sp.Date.Format("2006-01-02")

		if parts, err := s.getSplitParticipantsLocked(sp.ID); err == nil {
			sp.setParticipants(parts)
		}

		splits = append(splits, sp)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}

	return splits, nil
}

func (s *DBStore) GetSplitByID(id int, username string) (*SplitExpense, error) {
	return s.getSplitByIDLocked(id, username)
}

func (s *DBStore) getSplitByIDLocked(id int, username string) (*SplitExpense, error) {
	var sp SplitExpense
	var payerIsUserInt int
	err := s.db.QueryRow(
		"SELECT id, username, title, total_amount, payer_name, payer_is_user, category, date, split_type, note, created_at FROM splits WHERE id = ? AND username = ?",
		id, username,
	).Scan(&sp.ID, &sp.Username, &sp.Title, &sp.TotalAmount, &sp.PayerName, &payerIsUserInt, &sp.Category, &sp.Date, &sp.SplitType, &sp.Note, &sp.CreatedAt)
	if err != nil {
		return nil, err
	}
	sp.PayerIsUser = (payerIsUserInt == 1)
	sp.DateFmt = sp.Date.Format("2006-01-02")

	if parts, err := s.getSplitParticipantsLocked(sp.ID); err == nil {
		sp.setParticipants(parts)
	}

	return &sp, nil
}

func (sp *SplitExpense) setParticipants(parts []SplitParticipant) {
	for i := range parts {
		p := &parts[i]
		if p.IsUser {
			sp.UserShare = p.ShareAmount
		}
		// Whoever paid the bill owes nothing on it.
		if p.IsUser && sp.PayerIsUser || !sp.PayerIsUser && strings.EqualFold(strings.TrimSpace(p.Name), sp.PayerName) {
			p.Status = "settled"
		}
		if p.Status == "settled" {
			sp.SettledCount++
		}
	}
	sp.Participants = parts
	sp.TotalCount = len(parts)
	sp.IsSettled = len(parts) > 0 && sp.SettledCount == len(parts)
}

func (s *DBStore) getSplitParticipantsLocked(splitID int) ([]SplitParticipant, error) {
	rows, err := s.db.Query(
		"SELECT id, split_id, username, name, share_amount, is_user, debt_id, status FROM split_participants WHERE split_id = ? ORDER BY is_user DESC, id ASC",
		splitID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var parts []SplitParticipant
	for rows.Next() {
		var p SplitParticipant
		var isUserInt int
		var debtID sql.NullInt64
		if err := rows.Scan(&p.ID, &p.SplitID, &p.Username, &p.Name, &p.ShareAmount, &isUserInt, &debtID, &p.Status); err != nil {
			continue
		}
		p.IsUser = (isUserInt == 1)
		if debtID.Valid {
			d := int(debtID.Int64)
			p.DebtID = &d

			var dStatus string
			if err := s.db.QueryRow("SELECT status FROM debts WHERE id = ?", d).Scan(&dStatus); err == nil {
				if dStatus == "settled" {
					p.Status = "settled"
				}
			}
		}
		parts = append(parts, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	return parts, nil
}

func (s *DBStore) DeleteSplit(id int, username string) (bool, error) {
	// All or nothing. Nothing is removed unless the split belongs to this user:
	// the participants carry no owner check of their own.
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	res, err := tx.Exec("DELETE FROM splits WHERE id = ? AND username = ?", id, username)
	if err != nil {
		return false, err
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		return false, err
	}
	if _, err := tx.Exec("DELETE FROM debts WHERE split_id = ? AND username = ?", id, username); err != nil {
		return false, err
	}
	if _, err := tx.Exec("DELETE FROM split_participants WHERE split_id = ?", id); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// GetSettlementOverview aggregates debts by contact to calculate mutual net balances.
func (s *DBStore) GetSettlementOverview(username string) (*SettlementOverview, error) {

	rows, err := s.db.Query(
		"SELECT id, username, person_name, amount, amount_paid, type, due_date, note, status, created_at FROM debts WHERE username = ? AND status != 'settled' ORDER BY person_name ASC, created_at DESC",
		username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	contactMap := make(map[string]*ContactSettlement)
	var contactOrder []string

	for rows.Next() {
		var d Debt
		var dueDate sql.NullTime
		if err := rows.Scan(&d.ID, &d.Username, &d.PersonName, &d.Amount, &d.AmountPaid, &d.Type, &dueDate, &d.Note, &d.Status, &d.CreatedAt); err != nil {
			continue
		}
		if dueDate.Valid {
			t := dueDate.Time
			d.DueDate = &t
			d.DueDateFmt = t.Format("2006-01-02")
		}
		rem := d.Amount - d.AmountPaid
		if rem < 0 {
			rem = 0
		}
		d.Remaining = rem

		cName := strings.TrimSpace(d.PersonName)
		lookupKey := strings.ToLower(cName)

		cs, exists := contactMap[lookupKey]
		if !exists {
			cs = &ContactSettlement{
				ContactName: cName,
			}
			contactMap[lookupKey] = cs
			contactOrder = append(contactOrder, lookupKey)
		}

		if d.Type == "owing_me" {
			cs.TheyOweYou += rem
		} else {
			cs.YouOweThem += rem
		}
		cs.ActiveDebts = append(cs.ActiveDebts, d)
		cs.DebtIDs = append(cs.DebtIDs, d.ID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}

	overview := &SettlementOverview{
		Contacts: make([]ContactSettlement, 0),
	}

	for _, key := range contactOrder {
		cs := contactMap[key]
		cs.NetAmount = cs.TheyOweYou - cs.YouOweThem

		if cs.NetAmount > 0.005 {
			cs.Status = "they_owe"
			overview.TotalReceivableNet += cs.NetAmount
		} else if cs.NetAmount < -0.005 {
			cs.Status = "you_owe"
			overview.TotalPayableNet += math.Abs(cs.NetAmount)
		} else {
			cs.Status = "even"
		}

		overview.Contacts = append(overview.Contacts, *cs)
	}

	overview.OverallNet = overview.TotalReceivableNet - overview.TotalPayableNet
	overview.ContactsCount = len(overview.Contacts)

	sort.Slice(overview.Contacts, func(i, j int) bool {
		return math.Abs(overview.Contacts[i].NetAmount) > math.Abs(overview.Contacts[j].NetAmount)
	})

	return overview, nil
}

// SettleContactDebts simplifies or completes settlement with a contact.
func (s *DBStore) SettleContactDebts(username, contactName, mode string, accountID int, logTx bool) (*SettlementResult, error) {
	if err := s.checkAccountOwnership(username, accountID); err != nil {
		return nil, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	contactName = strings.TrimSpace(contactName)
	if contactName == "" {
		return nil, fmt.Errorf("contact name is required")
	}

	rows, err := tx.Query(
		"SELECT id, amount, amount_paid, type FROM debts WHERE username = ? AND LOWER(TRIM(person_name)) = LOWER(?) AND status != 'settled'",
		username, contactName,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type activeItem struct {
		id         int
		amount     float64
		amountPaid float64
		rem        float64
		debtType   string
	}

	var owingMeList []activeItem
	var iOweList []activeItem
	var totalOwingMe, totalIOwe float64

	for rows.Next() {
		var it activeItem
		if err := rows.Scan(&it.id, &it.amount, &it.amountPaid, &it.debtType); err != nil {
			return nil, err
		}
		it.rem = it.amount - it.amountPaid
		if it.rem <= 0 {
			continue
		}
		if it.debtType == "owing_me" {
			owingMeList = append(owingMeList, it)
			totalOwingMe += it.rem
		} else {
			iOweList = append(iOweList, it)
			totalIOwe += it.rem
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}

	currency := "₦"
	var userCurr string
	if err := tx.QueryRow("SELECT currency FROM users WHERE username = ?", username).Scan(&userCurr); err == nil && userCurr != "" {
		currency = userCurr
	}

	res := &SettlementResult{
		ContactName: contactName,
		Mode:        mode,
	}

	if mode == "offset_only" {
		offset := math.Min(totalOwingMe, totalIOwe)
		if offset <= 0.005 {
			return nil, fmt.Errorf("no mutual debts to offset with %s (debts are only in one direction)", contactName)
		}

		remOffset := offset
		for _, it := range owingMeList {
			if remOffset <= 0 {
				break
			}
			deduct := math.Min(it.rem, remOffset)
			newPaid := it.amountPaid + deduct
			newStatus := "partial"
			if newPaid >= it.amount-0.005 {
				newPaid = it.amount
				newStatus = "settled"
			}
			if _, err := tx.Exec("UPDATE debts SET amount_paid = ?, status = ? WHERE id = ?", newPaid, newStatus, it.id); err != nil {
				return nil, err
			}
			remOffset -= deduct
		}

		remOffset = offset
		for _, it := range iOweList {
			if remOffset <= 0 {
				break
			}
			deduct := math.Min(it.rem, remOffset)
			newPaid := it.amountPaid + deduct
			newStatus := "partial"
			if newPaid >= it.amount-0.005 {
				newPaid = it.amount
				newStatus = "settled"
			}
			if _, err := tx.Exec("UPDATE debts SET amount_paid = ?, status = ? WHERE id = ?", newPaid, newStatus, it.id); err != nil {
				return nil, err
			}
			remOffset -= deduct
		}

		res.OffsetAmount = offset
		res.Message = fmt.Sprintf("Successfully simplified debts! Offset %s of mutual debt with %s.", formatMoney(offset, currency), contactName)
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return res, nil
	}

	// Full Settlement Mode
	net := totalOwingMe - totalIOwe
	res.NetSettled = net

	for _, it := range append(owingMeList, iOweList...) {
		if _, err := tx.Exec("UPDATE debts SET amount_paid = amount, status = 'settled' WHERE id = ?", it.id); err != nil {
			return nil, err
		}
		// By debt, not by name: the same person can still owe on another split.
		if _, err := tx.Exec("UPDATE split_participants SET status = 'settled' WHERE debt_id = ? AND username = ?", it.id, username); err != nil {
			return nil, err
		}
	}

	if logTx && math.Abs(net) > 0.005 {
		now := s.now(username)
		if net > 0 {
			if _, err := tx.Exec(
				"INSERT INTO transactions (username, amount, category, note, date, type, tags, account_id, is_transfer) VALUES (?, ?, 'Debt Repayment', ?, ?, 'income', 'settlement', ?, 1)",
				username, net, fmt.Sprintf("Settlement received from %s", contactName), now, accountID,
			); err != nil {
				return nil, err
			}
		} else {
			if _, err := tx.Exec(
				"INSERT INTO transactions (username, amount, category, note, date, type, tags, account_id) VALUES (?, ?, 'Debt Repayment', ?, ?, 'expense', 'settlement', ?)",
				username, -net, fmt.Sprintf("Settlement paid to %s", contactName), now, accountID,
			); err != nil {
				return nil, err
			}
		}
	}

	if net > 0.005 {
		res.Message = fmt.Sprintf("All settled! %s paid you %s. Account is now completely squared up.", contactName, formatMoney(net, currency))
	} else if net < -0.005 {
		res.Message = fmt.Sprintf("All settled! You paid %s %s. Account is now completely squared up.", contactName, formatMoney(-net, currency))
	} else {
		res.Message = fmt.Sprintf("All debts with %s were fully offset and squared up to %s.", contactName, formatMoney(0, currency))
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return res, nil
}

// ─── Net Worth & Asset / Liability Models & Methods ──────────────────────────

type CustomAssetLiability struct {
	ID          int       `json:"id"`
	Username    string    `json:"username"`
	Name        string    `json:"name"`
	Type        string    `json:"type"`     // "asset" or "liability"
	Category    string    `json:"category"` // "investment", "property", "vehicle", "crypto", "cash_savings", "loan", "mortgage", "credit_card", "other"
	Amount      float64   `json:"amount"`
	Institution string    `json:"institution"`
	Notes       string    `json:"notes"`
	UpdatedAt   time.Time `json:"updated_at"`
	CreatedAt   time.Time `json:"created_at"`
}

type NetWorthItem struct {
	ID       int     `json:"id"`
	Source   string  `json:"source"` // "account", "goal", "debt", "subscription", "custom"
	Name     string  `json:"name"`
	Type     string  `json:"type"` // "asset" or "liability"
	Category string  `json:"category"`
	Amount   float64 `json:"amount"`
	Subtitle string  `json:"subtitle"`
	Icon     string  `json:"icon"`
	Color    string  `json:"color"`
}

type NetWorthTrendPoint struct {
	Date        string  `json:"date"`
	Label       string  `json:"label"`
	Assets      float64 `json:"assets"`
	Liabilities float64 `json:"liabilities"`
	NetWorth    float64 `json:"net_worth"`
}

type NetWorthOverview struct {
	Currency            string                 `json:"currency"`
	TotalAssets         float64                `json:"total_assets"`
	TotalLiabilities    float64                `json:"total_liabilities"`
	NetWorth            float64                `json:"net_worth"`
	LiquidAssets        float64                `json:"liquid_assets"`
	SavingsGoalsAssets  float64                `json:"savings_goals_assets"`
	ReceivablesAssets   float64                `json:"receivables_assets"`
	CustomAssets        float64                `json:"custom_assets"`
	BorrowedLiabilities float64                `json:"borrowed_liabilities"`
	SubscriptionOblig   float64                `json:"subscription_obligations"`
	CustomLiabilities   float64                `json:"custom_liabilities"`
	DebtToAssetRatio    float64                `json:"debt_to_asset_ratio"`
	SolvencyStatus      string                 `json:"solvency_status"`
	HealthScore         int                    `json:"health_score"`
	HealthRating        string                 `json:"health_rating"`
	RunwayMonths        float64                `json:"runway_months"`
	AssetsList          []NetWorthItem         `json:"assets_list"`
	LiabilitiesList     []NetWorthItem         `json:"liabilities_list"`
	CustomItems         []CustomAssetLiability `json:"custom_items"`
	Trend               []NetWorthTrendPoint   `json:"trend"`
}

func (s *DBStore) AddCustomAssetLiability(username string, item CustomAssetLiability) (*CustomAssetLiability, error) {

	item.Username = username
	item.Name = strings.TrimSpace(item.Name)
	if item.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	item.Type = strings.ToLower(strings.TrimSpace(item.Type))
	if item.Type != "asset" && item.Type != "liability" {
		item.Type = "asset"
	}
	item.Category = strings.TrimSpace(item.Category)
	if item.Category == "" {
		if item.Type == "asset" {
			item.Category = "investment"
		} else {
			item.Category = "loan"
		}
	}
	if !validMoney(item.Amount) {
		return nil, fmt.Errorf("invalid amount")
	}
	if item.Amount < 0 {
		item.Amount = math.Abs(item.Amount)
	}

	now := s.now(username)
	res, err := s.db.Exec(
		"INSERT INTO custom_assets_liabilities (username, name, type, category, amount, institution, notes, updated_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		username, item.Name, item.Type, item.Category, item.Amount, strings.TrimSpace(item.Institution), strings.TrimSpace(item.Notes), now, now,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	item.ID = int(id)
	item.CreatedAt = now
	item.UpdatedAt = now
	return &item, nil
}

func (s *DBStore) UpdateCustomAssetLiability(username string, id int, item CustomAssetLiability) (*CustomAssetLiability, error) {

	item.Name = strings.TrimSpace(item.Name)
	if item.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	item.Type = strings.ToLower(strings.TrimSpace(item.Type))
	if item.Type != "asset" && item.Type != "liability" {
		item.Type = "asset"
	}
	item.Category = strings.TrimSpace(item.Category)
	if item.Category == "" {
		if item.Type == "asset" {
			item.Category = "investment"
		} else {
			item.Category = "loan"
		}
	}
	if !validMoney(item.Amount) {
		return nil, fmt.Errorf("invalid amount")
	}
	if item.Amount < 0 {
		item.Amount = math.Abs(item.Amount)
	}

	now := s.now(username)
	res, err := s.db.Exec(
		"UPDATE custom_assets_liabilities SET name = ?, type = ?, category = ?, amount = ?, institution = ?, notes = ?, updated_at = ? WHERE id = ? AND username = ?",
		item.Name, item.Type, item.Category, item.Amount, strings.TrimSpace(item.Institution), strings.TrimSpace(item.Notes), now, id, username,
	)
	if err != nil {
		return nil, err
	}
	rowsAff, _ := res.RowsAffected()
	if rowsAff == 0 {
		return nil, fmt.Errorf("item not found")
	}

	item.ID = id
	item.Username = username
	item.UpdatedAt = now
	return &item, nil
}

func (s *DBStore) DeleteCustomAssetLiability(username string, id int) (bool, error) {

	res, err := s.db.Exec("DELETE FROM custom_assets_liabilities WHERE id = ? AND username = ?", id, username)
	if err != nil {
		return false, err
	}
	rowsAff, _ := res.RowsAffected()
	return rowsAff > 0, nil
}

func (s *DBStore) GetCustomAssetLiabilities(username string) ([]CustomAssetLiability, error) {

	rows, err := s.db.Query(
		"SELECT id, username, name, type, category, amount, institution, notes, updated_at, created_at FROM custom_assets_liabilities WHERE username = ? ORDER BY type ASC, amount DESC",
		username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []CustomAssetLiability
	for rows.Next() {
		var it CustomAssetLiability
		if err := rows.Scan(&it.ID, &it.Username, &it.Name, &it.Type, &it.Category, &it.Amount, &it.Institution, &it.Notes, &it.UpdatedAt, &it.CreatedAt); err != nil {
			continue
		}
		list = append(list, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if list == nil {
		list = []CustomAssetLiability{}
	}
	return list, nil
}

func (s *DBStore) RecordNetWorthSnapshot(username string, totalAssets, totalLiabilities, netWorth float64) error {
	today := s.now(username).Format("2006-01-02")
	now := s.now(username)
	res, err := s.db.Exec(
		"UPDATE net_worth_snapshots SET total_assets = ?, total_liabilities = ?, net_worth = ?, created_at = ? WHERE username = ? AND date = ?",
		totalAssets, totalLiabilities, netWorth, now, username, today,
	)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	// Checked again in the same statement, so two page loads cannot both add today.
	_, err = s.db.Exec(`
		INSERT INTO net_worth_snapshots (username, date, total_assets, total_liabilities, net_worth, created_at)
		SELECT ?, ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM net_worth_snapshots WHERE username = ? AND date = ?)`,
		username, today, totalAssets, totalLiabilities, netWorth, now, username, today,
	)
	return err
}

// walletTypeLabel names a wallet type in plain words.
func walletTypeLabel(kind string) string {
	switch kind {
	case "bank":
		return "Bank account"
	case "mobile_money":
		return "Mobile money"
	case "cash":
		return "Cash"
	case "":
		return "Wallet"
	}
	return strings.ReplaceAll(kind, "_", " ")
}

// customItemLabel turns a stored category such as "car_loan" into "Car loan".
func customItemLabel(category string) string {
	if category == "" || category == "other" {
		return "Added by you"
	}
	label := strings.ReplaceAll(category, "_", " ")
	return strings.ToUpper(label[:1]) + label[1:]
}

func (s *DBStore) GetNetWorthOverview(username string) (*NetWorthOverview, error) {
	currency := "₦"
	prof, _ := s.GetProfile(username)
	if prof != nil && prof.Currency != "" {
		currency = prof.Currency
	}

	overview := &NetWorthOverview{
		Currency:        currency,
		AssetsList:      []NetWorthItem{},
		LiabilitiesList: []NetWorthItem{},
		CustomItems:     []CustomAssetLiability{},
		Trend:           []NetWorthTrendPoint{},
	}

	// 1. Liquid Accounts / Wallets
	accounts, _ := s.GetAccounts(username)
	for _, acc := range accounts {
		overview.LiquidAssets += acc.CurrentBalance
		overview.AssetsList = append(overview.AssetsList, NetWorthItem{
			ID:       acc.ID,
			Source:   "account",
			Name:     acc.Name,
			Type:     "asset",
			Category: "Liquid Wallet (" + acc.Type + ")",
			Amount:   acc.CurrentBalance,
			Subtitle: walletTypeLabel(acc.Type),
			Icon:     acc.Icon,
			Color:    acc.Color,
		})
	}

	// 2. Savings Goals
	goals, _, _ := s.GetGoals(username)
	for _, g := range goals {
		if g.SavedAmount > 0 {
			overview.SavingsGoalsAssets += g.SavedAmount
			overview.AssetsList = append(overview.AssetsList, NetWorthItem{
				ID:       g.ID,
				Source:   "goal",
				Name:     g.Name,
				Type:     "asset",
				Category: "Savings Goal",
				Amount:   g.SavedAmount,
				Subtitle: fmt.Sprintf("Savings goal, %d%% of %s", int((g.SavedAmount/g.TargetAmount)*100), formatMoney(g.TargetAmount, currency)),
				Icon:     g.Emoji,
				Color:    g.Color,
			})
		}
	}

	// 3. Debts (Receivables vs. Borrowed)
	debts, _, _ := s.GetDebts(username)
	for _, d := range debts {
		if d.Status == "settled" {
			continue
		}
		rem := d.Remaining
		if rem <= 0.001 {
			rem = d.Amount - d.AmountPaid
		}
		if rem <= 0.001 {
			continue
		}
		dueStr := "no due date"
		if d.DueDate != nil {
			dueStr = "due " + d.DueDate.Format("Jan 02")
		} else if d.DueDateFmt != "" {
			dueStr = "due " + d.DueDateFmt
		}

		switch d.Type {
		case "owing_me", "lent":
			overview.ReceivablesAssets += rem
			overview.AssetsList = append(overview.AssetsList, NetWorthItem{
				ID:       d.ID,
				Source:   "debt",
				Name:     "Owed by " + d.PersonName,
				Type:     "asset",
				Category: "IOU Receivable",
				Amount:   rem,
				Subtitle: fmt.Sprintf("%s in total, %s", formatMoney(d.Amount, currency), dueStr),
				Color:    "#10B981",
			})
		case "i_owe", "borrowed":
			overview.BorrowedLiabilities += rem
			overview.LiabilitiesList = append(overview.LiabilitiesList, NetWorthItem{
				ID:       d.ID,
				Source:   "debt",
				Name:     "Owed to " + d.PersonName,
				Type:     "liability",
				Category: "Debt Payable",
				Amount:   rem,
				Subtitle: fmt.Sprintf("%s in total, %s", formatMoney(d.Amount, currency), dueStr),
				Color:    "#EF4444",
			})
		}
	}

	// 4. Regular bills. They are future spending, not money owed, so they stay out of
	// the liabilities and only stand in for monthly spending when there is none yet.
	subs, _ := s.GetSubscriptions(username)
	for _, sub := range subs {
		if sub.Status != "active" {
			continue
		}
		monthlyAmt := sub.Amount
		if strings.ToLower(sub.BillingCycle) == "yearly" {
			monthlyAmt = sub.Amount / 12
		}
		overview.SubscriptionOblig += monthlyAmt
	}

	// 5. Custom Assets & Liabilities
	customs, _ := s.GetCustomAssetLiabilities(username)
	overview.CustomItems = customs
	for _, ci := range customs {
		if ci.Type == "asset" {
			overview.CustomAssets += ci.Amount
			sub := ci.Institution
			if sub == "" {
				sub = customItemLabel(ci.Category)
			}
			overview.AssetsList = append(overview.AssetsList, NetWorthItem{
				ID:       ci.ID,
				Source:   "custom",
				Name:     ci.Name,
				Type:     "asset",
				Category: strings.Title(strings.ReplaceAll(ci.Category, "_", " ")),
				Amount:   ci.Amount,
				Subtitle: sub,

				Color: "#065F46",
			})
		} else {
			overview.CustomLiabilities += ci.Amount
			sub := ci.Institution
			if sub == "" {
				sub = customItemLabel(ci.Category)
			}
			overview.LiabilitiesList = append(overview.LiabilitiesList, NetWorthItem{
				ID:       ci.ID,
				Source:   "custom",
				Name:     ci.Name,
				Type:     "liability",
				Category: strings.Title(strings.ReplaceAll(ci.Category, "_", " ")),
				Amount:   ci.Amount,
				Subtitle: sub,

				Color: "#991B1B",
			})
		}
	}

	// Totals
	overview.TotalAssets = overview.LiquidAssets + overview.SavingsGoalsAssets + overview.ReceivablesAssets + overview.CustomAssets
	overview.TotalLiabilities = overview.BorrowedLiabilities + overview.CustomLiabilities
	overview.NetWorth = overview.TotalAssets - overview.TotalLiabilities

	// Key Ratios
	if overview.TotalAssets > 0 {
		overview.DebtToAssetRatio = (overview.TotalLiabilities / overview.TotalAssets) * 100
	} else if overview.TotalLiabilities > 0 {
		overview.DebtToAssetRatio = 100.0
	} else {
		overview.DebtToAssetRatio = 0.0
	}

	if overview.NetWorth >= 0 {
		overview.SolvencyStatus = "Solvent"
	} else {
		overview.SolvencyStatus = "Insolvent"
	}

	// Average Monthly Expense & Runway
	var avgMonthlyExpense float64
	var totalExpensesLast3Months float64
	threeMonthsAgo := s.now(username).AddDate(0, -3, 0)
	err := s.db.QueryRow(
		"SELECT COALESCE(SUM(amount), 0) FROM transactions WHERE username = ? AND type = 'expense' AND is_transfer = 0 AND date >= ?",
		username, threeMonthsAgo,
	).Scan(&totalExpensesLast3Months)
	if err == nil && totalExpensesLast3Months > 0 {
		avgMonthlyExpense = totalExpensesLast3Months / 3.0
	} else {
		avgMonthlyExpense = overview.SubscriptionOblig
	}

	if avgMonthlyExpense > 0 {
		overview.RunwayMonths = math.Round((overview.LiquidAssets/avgMonthlyExpense)*10) / 10
	} else {
		if overview.LiquidAssets > 0 {
			overview.RunwayMonths = 12.0
		} else {
			overview.RunwayMonths = 0.0
		}
	}

	// Financial Health Score Calculation (0 - 100)
	score := 0
	// 1. Debt to Asset Score (max 40)
	if overview.TotalLiabilities <= 0.01 {
		score += 40
	} else if overview.DebtToAssetRatio < 15 {
		score += 38
	} else if overview.DebtToAssetRatio < 30 {
		score += 32
	} else if overview.DebtToAssetRatio < 50 {
		score += 24
	} else if overview.DebtToAssetRatio < 75 {
		score += 15
	} else if overview.DebtToAssetRatio < 100 {
		score += 8
	}

	// 2. Liquidity & Emergency Cushion Score (max 30)
	if overview.RunwayMonths >= 6 {
		score += 30
	} else if overview.RunwayMonths >= 3 {
		score += 24
	} else if overview.RunwayMonths >= 1 {
		score += 16
	} else if overview.LiquidAssets > 0 {
		score += 10
	}

	// 3. Wealth & Savings Goal Progress (max 30)
	if overview.SavingsGoalsAssets > 0 {
		score += 15
	}
	if overview.NetWorth > 0 {
		score += 15
	}

	if score > 100 {
		score = 100
	}
	overview.HealthScore = score

	if score >= 85 {
		overview.HealthRating = "Exceptional"
	} else if score >= 70 {
		overview.HealthRating = "Strong"
	} else if score >= 55 {
		overview.HealthRating = "Healthy"
	} else if score >= 40 {
		overview.HealthRating = "Fair"
	} else {
		overview.HealthRating = "Needs Attention"
	}

	// Record today's snapshot asynchronously/synchronously
	_ = s.RecordNetWorthSnapshot(username, overview.TotalAssets, overview.TotalLiabilities, overview.NetWorth)

	// Build the 6-month trend from recorded snapshots only. Months without one
	// are left out: guessing them would show growth that never happened.
	now := s.now(username)
	thisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	for i := 5; i >= 0; i-- {
		m := thisMonth.AddDate(0, -i, 0)
		p := NetWorthTrendPoint{Date: m.Format("2006-01"), Label: m.Format("Jan 06")}
		if i == 0 {
			p.Assets, p.Liabilities, p.NetWorth = overview.TotalAssets, overview.TotalLiabilities, overview.NetWorth
		} else {
			err := s.db.QueryRow(
				"SELECT total_assets, total_liabilities, net_worth FROM net_worth_snapshots WHERE username = ? AND date LIKE ? ORDER BY date DESC LIMIT 1",
				username, p.Date+"%",
			).Scan(&p.Assets, &p.Liabilities, &p.NetWorth)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
		}
		overview.Trend = append(overview.Trend, p)
	}

	return overview, nil
}

// ─── Receipt & Document OCR Models & Methods ────────────────────────────────

// Receipt represents a scanned or uploaded receipt document.
type Receipt struct {
	ID                int        `json:"id"`
	Username          string     `json:"username"`
	FilePath          string     `json:"file_path"`
	OriginalFilename  string     `json:"original_filename"`
	Merchant          string     `json:"merchant"`
	TotalAmount       float64    `json:"total_amount"`
	TaxAmount         float64    `json:"tax_amount"`
	TipAmount         float64    `json:"tip_amount"`
	ReceiptDate       *time.Time `json:"receipt_date"`
	ReceiptDateStr    string     `json:"receipt_date_str"`
	SuggestedCategory string     `json:"suggested_category"`
	RawOCRText        string     `json:"raw_ocr_text"`
	Status            string     `json:"status"` // "scanned", "linked", "archived"
	TransactionID     int        `json:"transaction_id"`
	CreatedAt         time.Time  `json:"created_at"`
	CreatedAtStr      string     `json:"created_at_str"`
}

type ReceiptSummary struct {
	TotalCount     int     `json:"total_count"`
	TotalAmount    float64 `json:"total_amount"`
	LinkedCount    int     `json:"linked_count"`
	UnlinkedCount  int     `json:"unlinked_count"`
	RecentMerchant string  `json:"recent_merchant"`
}

type ParsedReceiptData struct {
	Merchant          string     `json:"merchant"`
	TotalAmount       float64    `json:"total_amount"`
	TaxAmount         float64    `json:"tax_amount"`
	TipAmount         float64    `json:"tip_amount"`
	ReceiptDate       *time.Time `json:"receipt_date"`
	ReceiptDateStr    string     `json:"receipt_date_str"`
	SuggestedCategory string     `json:"suggested_category"`
	LineItems         []string   `json:"line_items"`
	RawText           string     `json:"raw_text"`
	Confidence        float64    `json:"confidence"`
}

// receiptNumber matches a price: digits grouped in thousands ("12,500.00",
// "12.500,00", "12,500") or plain digits with two decimals ("45.20").
const receiptNumber = `([0-9]{1,3}(?:[.,][0-9]{3})+(?:[.,][0-9]{2})?|[0-9]+[.,][0-9]{2})\b`

// receiptGap is what may stand between a label and its price, including a tax
// rate ("VAT 7.5% 872.09") and a currency sign.
const receiptGap = `[^\d$€£₦]*(?:[0-9]+(?:\.[0-9]+)?\s*%[^\d$€£₦]*)?[$€£₦]?\s*`

var (
	receiptPriceRegex = regexp.MustCompile(receiptNumber)
	receiptTaxRegex   = regexp.MustCompile(`(?i)\b(?:tax|vat|hst|gst)\b` + receiptGap + receiptNumber)
	receiptTipRegex   = regexp.MustCompile(`(?i)\b(?:tip|gratuity)\b` + receiptGap + receiptNumber)

	// Labels that name the amount charged, most reliable first.
	receiptTotalRegexes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:grand\s+total|net\s+total|total\s+(?:due|payable|amount)|(?:amount|balance)\s+(?:due|payable))\b` + receiptGap + receiptNumber),
		regexp.MustCompile(`(?i)\btotal\b` + receiptGap + receiptNumber),
		regexp.MustCompile(`(?i)\b(?:amount|due|balance|paid|charged|sum)\b` + receiptGap + receiptNumber),
	}
	// Lines whose price is not the amount charged.
	receiptNotTotalRegex = regexp.MustCompile(`(?i)\bsub[\s-]*total\b|\bchange\b|\btendered\b|\bcash\s+(?:paid|given|received)\b|\bamount\s+(?:given|received)\b|\b(?:discount|savings?|saved)\b|\btotal\s+(?:tax|vat|gst|hst|items?|qty)\b|\b(?:tax|vat|gst|hst)\s+(?:total|amount)\b`)
)

// parseReceiptNumber reads a receiptNumber match. A separator followed by
// exactly two final digits is the decimal point; any other groups thousands.
func parseReceiptNumber(s string) float64 {
	decimals := ""
	if n := len(s); n > 3 && (s[n-3] == '.' || s[n-3] == ',') {
		s, decimals = s[:n-3], "."+s[n-2:]
	}
	v, err := strconv.ParseFloat(strings.NewReplacer(".", "", ",", "").Replace(s)+decimals, 64)
	if err != nil {
		return 0
	}
	return v
}

func amountAfter(label *regexp.Regexp, line string) float64 {
	if m := label.FindStringSubmatch(line); m != nil {
		return parseReceiptNumber(m[1])
	}
	return 0
}

// receiptTotal finds the amount charged: the best total label, searching
// upwards because totals sit near the bottom, else the largest price printed.
func receiptTotal(lines []string) float64 {
	for _, label := range receiptTotalRegexes {
		for i := len(lines) - 1; i >= 0; i-- {
			if receiptNotTotalRegex.MatchString(lines[i]) {
				continue
			}
			if v := amountAfter(label, lines[i]); v > 0 {
				return v
			}
		}
	}
	var largest float64
	for _, line := range lines {
		if receiptNotTotalRegex.MatchString(line) {
			continue
		}
		for _, m := range receiptPriceRegex.FindAllString(line, -1) {
			// Without two decimals this could be a weight or an ID, not a price.
			if n := len(m); m[n-3] != '.' && m[n-3] != ',' {
				continue
			}
			if v := parseReceiptNumber(m); v > largest && v < 500000 { // sanity ceiling
				largest = v
			}
		}
	}
	return largest
}

// ParseReceiptText uses pattern recognition and heuristic OCR analysis to parse receipt text.
func ParseReceiptText(text string) ParsedReceiptData {
	return parseReceiptTextAt(text, time.Now())
}

// parseReceiptTextAt uses now when the receipt shows no date.
func parseReceiptTextAt(text string, now time.Time) ParsedReceiptData {
	data := ParsedReceiptData{
		RawText:           text,
		SuggestedCategory: "",
		Confidence:        0.75,
	}

	lines := strings.Split(text, "\n")
	var cleanLines []string
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if trimmed != "" {
			cleanLines = append(cleanLines, trimmed)
		}
	}

	lowerText := strings.ToLower(text)

	// 1. Merchant Detection
	knownMerchants := []struct {
		Name     string
		Category string
		Keywords []string
	}{
		{"Starbucks", "food", []string{"starbucks", "starbucks coffee"}},
		{"Walmart", "groceries", []string{"walmart", "wal-mart", "supercenter"}},
		{"Target", "shopping", []string{"target"}},
		{"Amazon", "shopping", []string{"amazon", "amzn", "prime"}},
		{"McDonald's", "food", []string{"mcdonald", "mcdonald's", "golden arches"}},
		{"Whole Foods", "groceries", []string{"whole foods", "wholefoods"}},
		{"Trader Joe's", "groceries", []string{"trader joe", "trader joe's"}},
		{"Costco", "groceries", []string{"costco", "costco wholesale"}},
		{"Kroger", "groceries", []string{"kroger"}},
		{"Safeway", "groceries", []string{"safeway"}},
		{"Aldi", "groceries", []string{"aldi"}},
		{"Shell", "transport", []string{"shell", "shell oil", "shell station"}},
		{"Chevron", "transport", []string{"chevron"}},
		{"ExxonMobil", "transport", []string{"exxon", "mobil"}},
		{"BP", "transport", []string{"bp oil", "bp gas"}},
		{"Uber", "transport", []string{"uber", "uber trip", "uber eats"}},
		{"Lyft", "transport", []string{"lyft", "lyft ride"}},
		{"Apple Store", "shopping", []string{"apple store", "apple.com", "apple retail"}},
		{"Best Buy", "shopping", []string{"best buy"}},
		{"CVS Pharmacy", "health", []string{"cvs", "cvs pharmacy"}},
		{"Walgreens", "health", []string{"walgreens"}},
		{"Home Depot", "housing", []string{"home depot"}},
		{"Lowe's", "housing", []string{"lowes", "lowe's"}},
		{"Subway", "food", []string{"subway"}},
		{"Chipotle", "food", []string{"chipotle"}},
		{"Taco Bell", "food", []string{"taco bell"}},
		{"Domino's Pizza", "food", []string{"domino's", "dominos"}},
		{"7-Eleven", "groceries", []string{"7-eleven", "7 eleven"}},
		{"Dunkin'", "food", []string{"dunkin", "dunkin donuts"}},
		{"Panera Bread", "food", []string{"panera", "panera bread"}},
	}

	for _, km := range knownMerchants {
		for _, kw := range km.Keywords {
			if strings.Contains(lowerText, kw) {
				data.Merchant = km.Name
				data.SuggestedCategory = km.Category
				data.Confidence += 0.15
				break
			}
		}
		if data.Merchant != "" {
			break
		}
	}

	// Fallback merchant detection from top lines
	if data.Merchant == "" {
		for i, line := range cleanLines {
			if i >= 6 {
				break
			}
			upper := strings.ToUpper(line)
			if strings.Contains(upper, "RECEIPT") || strings.Contains(upper, "INVOICE") ||
				strings.Contains(upper, "WELCOME") || strings.Contains(upper, "TEL") ||
				strings.Contains(upper, "PHONE") || strings.Contains(upper, "STORE #") ||
				strings.Contains(upper, "ORDER #") || strings.Contains(upper, "DATE:") ||
				strings.Contains(upper, "CASHIER") || strings.Contains(upper, "TERMINAL") {
				continue
			}
			// Must have at least 3 letters
			letters := 0
			for _, r := range line {
				if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
					letters++
				}
			}
			if letters >= 3 {
				cleanMerchant := strings.Trim(line, "*#=-:_~ ")
				if len(cleanMerchant) > 0 {
					data.Merchant = strings.Title(strings.ToLower(cleanMerchant))
					break
				}
			}
		}
	}

	if data.Merchant == "" {
		data.Merchant = "Receipt Purchase"
	}

	// 2. Amount Detection (Total, Subtotal, Tax, Tip)
	data.TotalAmount = receiptTotal(cleanLines)
	for _, line := range cleanLines {
		if data.TaxAmount == 0 {
			data.TaxAmount = amountAfter(receiptTaxRegex, line)
		}
		if data.TipAmount == 0 {
			data.TipAmount = amountAfter(receiptTipRegex, line)
		}
	}

	// 3. Date Detection
	dateRegex1 := regexp.MustCompile(`\b(\d{4})[-/.](\d{1,2})[-/.](\d{1,2})\b`)   // 2026-09-15
	dateRegex2 := regexp.MustCompile(`\b(\d{1,2})[-/.](\d{1,2})[-/.](\d{2,4})\b`) // 09/15/2026
	dateRegex3 := regexp.MustCompile(`(?i)\b(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)[a-z]*\s+(\d{1,2}),?\s+(\d{4})\b`)

	var parsedDate *time.Time

	for _, line := range cleanLines {
		if match := dateRegex1.FindStringSubmatch(line); len(match) == 4 {
			y, _ := strconv.Atoi(match[1])
			m, _ := strconv.Atoi(match[2])
			d, _ := strconv.Atoi(match[3])
			if y > 2000 && y < 2035 && m >= 1 && m <= 12 && d >= 1 && d <= 31 {
				t := time.Date(y, time.Month(m), d, 12, 0, 0, 0, time.UTC)
				parsedDate = &t
				break
			}
		}
		if match := dateRegex2.FindStringSubmatch(line); len(match) == 4 {
			m, _ := strconv.Atoi(match[1])
			d, _ := strconv.Atoi(match[2])
			y, _ := strconv.Atoi(match[3])
			if y < 100 {
				y += 2000
			}
			if y > 2000 && y < 2035 && m >= 1 && m <= 12 && d >= 1 && d <= 31 {
				t := time.Date(y, time.Month(m), d, 12, 0, 0, 0, time.UTC)
				parsedDate = &t
				break
			}
		}
		if match := dateRegex3.FindStringSubmatch(line); len(match) == 4 {
			monthStr := strings.ToLower(match[1])
			d, _ := strconv.Atoi(match[2])
			y, _ := strconv.Atoi(match[3])
			monthsMap := map[string]time.Month{
				"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
				"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
			}
			if mo, ok := monthsMap[monthStr[:3]]; ok && y > 2000 && y < 2035 && d >= 1 && d <= 31 {
				t := time.Date(y, mo, d, 12, 0, 0, 0, time.UTC)
				parsedDate = &t
				break
			}
		}
	}

	if parsedDate == nil {
		parsedDate = &now
	}
	data.ReceiptDate = parsedDate
	data.ReceiptDateStr = parsedDate.Format("2006-01-02")

	// 4. Category Classification if not already determined by known merchant
	if data.SuggestedCategory == "" {
		categoryKeywords := map[string][]string{
			"food":          {"coffee", "latte", "espresso", "sandwich", "burger", "pizza", "diner", "cafe", "restaurant", "grill", "bakery", "mcdonald", "starbucks"},
			"groceries":     {"grocery", "market", "supermarket", "produce", "milk", "bread", "fruit", "vegetable", "cheese", "snack", "eggs", "meat", "deli"},
			"transport":     {"fuel", "gas", "gasoline", "diesel", "unleaded", "regular", "pump", "gallon", "liters", "parking", "toll", "transit", "uber", "lyft", "taxi"},
			"shopping":      {"apparel", "clothing", "shoes", "electronics", "gadget", "mall", "fashion", "retail", "hardware", "tool"},
			"utilities":     {"electric", "water", "internet", "wifi", "cable", "phone", "telecom", "utility", "sewer", "power"},
			"health":        {"pharmacy", "medicine", "pill", "prescription", "rx", "doctor", "clinic", "dental", "optical", "health", "vitamin"},
			"housing":       {"rent", "furniture", "appliance", "plumbing", "paint", "garden", "home improvement"},
			"entertainment": {"cinema", "movie", "ticket", "game", "theater", "concert", "museum", "show", "event"},
		}

		for cat, kws := range categoryKeywords {
			for _, kw := range kws {
				if strings.Contains(lowerText, kw) {
					data.SuggestedCategory = cat
					break
				}
			}
			if data.SuggestedCategory != "" {
				break
			}
		}
	}

	if data.SuggestedCategory == "" {
		data.SuggestedCategory = "food"
	}

	// 5. Line items extraction
	for _, line := range cleanLines {
		upper := strings.ToUpper(line)
		if strings.Contains(upper, "TOTAL") || strings.Contains(upper, "SUBTOTAL") ||
			strings.Contains(upper, "TAX") || strings.Contains(upper, "TIP") ||
			strings.Contains(upper, "CASH") || strings.Contains(upper, "CHANGE") ||
			strings.Contains(upper, "BALANCE") || strings.Contains(upper, "CARD") ||
			strings.Contains(upper, "INVOICE") || strings.Contains(upper, "RECEIPT") ||
			strings.Contains(upper, "DATE") || strings.Contains(upper, "TEL") {
			continue
		}
		if receiptPriceRegex.MatchString(line) {
			data.LineItems = append(data.LineItems, line)
			if len(data.LineItems) >= 10 {
				break
			}
		}
	}

	if data.Confidence > 0.98 {
		data.Confidence = 0.98
	}

	return data
}

func (s *DBStore) CreateReceipt(username, filePath, originalFilename, merchant string, totalAmount, taxAmount, tipAmount float64, receiptDate *time.Time, suggestedCategory, rawOCRText string) (*Receipt, error) {
	return s.CreateReceiptWithFile(username, filePath, nil, originalFilename, merchant, totalAmount, taxAmount, tipAmount, receiptDate, suggestedCategory, rawOCRText)
}

// CreateReceiptWithFile saves a receipt and its uploaded file together. Files
// live in the database, not on disk, because serverless hosts have no lasting
// writable disk. A nil file saves only the record.
func (s *DBStore) CreateReceiptWithFile(username, filePath string, file []byte, originalFilename, merchant string, totalAmount, taxAmount, tipAmount float64, receiptDate *time.Time, suggestedCategory, rawOCRText string) (*Receipt, error) {

	rDate := s.now(username)
	if receiptDate != nil && !receiptDate.IsZero() {
		rDate = *receiptDate
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if file != nil {
		if _, err := tx.Exec("INSERT INTO receipt_files (file_path, username, data) VALUES (?, ?, ?)", filePath, username, file); err != nil {
			return nil, err
		}
	}
	res, err := tx.Exec(
		`INSERT INTO receipts (username, file_path, original_filename, merchant, total_amount, tax_amount, tip_amount, receipt_date, suggested_category, raw_ocr_text, status, transaction_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'scanned', 0)`,
		username, filePath, originalFilename, merchant, totalAmount, taxAmount, tipAmount, rDate, suggestedCategory, rawOCRText,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	r := &Receipt{
		ID:                int(id),
		Username:          username,
		FilePath:          filePath,
		OriginalFilename:  originalFilename,
		Merchant:          merchant,
		TotalAmount:       totalAmount,
		TaxAmount:         taxAmount,
		TipAmount:         tipAmount,
		ReceiptDate:       &rDate,
		ReceiptDateStr:    rDate.Format("2006-01-02"),
		SuggestedCategory: suggestedCategory,
		RawOCRText:        rawOCRText,
		Status:            "scanned",
		TransactionID:     0,
		CreatedAt:         s.now(username),
		CreatedAtStr:      s.now(username).Format("Jan 02, 2006"),
	}
	return r, nil
}

func (s *DBStore) GetReceipts(username string) ([]Receipt, ReceiptSummary, error) {

	var summary ReceiptSummary

	rows, err := s.db.Query(
		`SELECT id, username, file_path, original_filename, merchant, total_amount, tax_amount, tip_amount,
		        receipt_date, suggested_category, raw_ocr_text, status, transaction_id, created_at
		 FROM receipts
		 WHERE username = ?
		 ORDER BY created_at DESC, id DESC`,
		username,
	)
	if err != nil {
		return nil, summary, err
	}
	defer rows.Close()

	var list []Receipt
	for rows.Next() {
		var r Receipt
		var rDate time.Time
		if err := rows.Scan(
			&r.ID, &r.Username, &r.FilePath, &r.OriginalFilename, &r.Merchant,
			&r.TotalAmount, &r.TaxAmount, &r.TipAmount, &rDate,
			&r.SuggestedCategory, &r.RawOCRText, &r.Status, &r.TransactionID, &r.CreatedAt,
		); err != nil {
			log.Printf("receipt scan error: %v", err)
			continue
		}
		r.ReceiptDate = &rDate
		r.ReceiptDateStr = rDate.Format("2006-01-02")
		r.CreatedAtStr = r.CreatedAt.Format("Jan 02, 2006")

		summary.TotalCount++
		summary.TotalAmount += r.TotalAmount
		if r.TransactionID > 0 || r.Status == "linked" {
			summary.LinkedCount++
		} else {
			summary.UnlinkedCount++
		}
		if summary.RecentMerchant == "" && r.Merchant != "" {
			summary.RecentMerchant = r.Merchant
		}

		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, ReceiptSummary{}, err
	}
	if list == nil {
		list = []Receipt{}
	}
	return list, summary, nil
}

func (s *DBStore) GetReceiptByID(id int, username string) (*Receipt, error) {

	var r Receipt
	var rDate time.Time
	err := s.db.QueryRow(
		`SELECT id, username, file_path, original_filename, merchant, total_amount, tax_amount, tip_amount,
		        receipt_date, suggested_category, raw_ocr_text, status, transaction_id, created_at
		 FROM receipts
		 WHERE id = ? AND username = ?`,
		id, username,
	).Scan(
		&r.ID, &r.Username, &r.FilePath, &r.OriginalFilename, &r.Merchant,
		&r.TotalAmount, &r.TaxAmount, &r.TipAmount, &rDate,
		&r.SuggestedCategory, &r.RawOCRText, &r.Status, &r.TransactionID, &r.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	r.ReceiptDate = &rDate
	r.ReceiptDateStr = rDate.Format("2006-01-02")
	r.CreatedAtStr = r.CreatedAt.Format("Jan 02, 2006")
	return &r, nil
}

func (s *DBStore) LinkReceiptToTransaction(receiptID, transactionID int, username string) error {

	_, err := s.db.Exec(
		"UPDATE receipts SET transaction_id = ?, status = 'linked' WHERE id = ? AND username = ?",
		transactionID, receiptID, username,
	)
	return err
}

func (s *DBStore) DeleteReceipt(id int, username string) error {

	var filePath string
	_ = s.db.QueryRow("SELECT file_path FROM receipts WHERE id = ? AND username = ?", id, username).Scan(&filePath)

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM receipts WHERE id = ? AND username = ?", id, username); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM receipt_files WHERE file_path = ? AND username = ?", filePath, username); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	// Older receipts may still have a file on disk. Stored paths are URL paths ("/uploads/receipts/<name>"); map back to disk by base name only.
	if strings.HasPrefix(filePath, "/uploads/receipts/") {
		_ = os.Remove(filepath.Join("uploads", "receipts", filepath.Base(filePath)))
	}
	return nil
}

// ─── Step 11: Cash Flow Forecasting & Runway Predictor ─────────────────────────

type RecurringIncome struct {
	ID          int       `json:"id"`
	Username    string    `json:"username"`
	Name        string    `json:"name"`
	Amount      float64   `json:"amount"`
	Frequency   string    `json:"frequency"` // "weekly", "biweekly", "semi_monthly", "monthly"
	NextPayDate time.Time `json:"next_pay_date"`
	NextPayFmt  string    `json:"next_pay_fmt"`
	Category    string    `json:"category"`
	Status      string    `json:"status"` // "active", "paused"
	CreatedAt   time.Time `json:"created_at"`
}

type CashFlowSettings struct {
	Username               string  `json:"username"`
	SafetyBuffer           float64 `json:"safety_buffer"`
	DiscretionaryDailyBurn float64 `json:"discretionary_daily_burn"`
}

type ForecastEvent struct {
	Date            string  `json:"date"`         // YYYY-MM-DD
	DisplayDate     string  `json:"display_date"` // "Oct 15"
	Title           string  `json:"title"`
	Type            string  `json:"type"` // "income", "subscription", "debt_payment", "debt_collection", "planned_expense"
	Amount          float64 `json:"amount"`
	Category        string  `json:"category"`
	Icon            string  `json:"icon"`
	Color           string  `json:"color"`
	IsDiscretionary bool    `json:"is_discretionary"`
	SourceID        int     `json:"source_id,omitempty"`
}

type ForecastDayPoint struct {
	Date           string          `json:"date"`         // YYYY-MM-DD
	DisplayDate    string          `json:"display_date"` // "Oct 03"
	DayIndex       int             `json:"day_index"`
	DayOfWeek      string          `json:"day_of_week"` // "Fri"
	OpeningBalance float64         `json:"opening_balance"`
	ClosingBalance float64         `json:"closing_balance"`
	Inflows        float64         `json:"inflows"`
	Outflows       float64         `json:"outflows"`
	NetChange      float64         `json:"net_change"`
	Events         []ForecastEvent `json:"events"`
	IsBelowSafety  bool            `json:"is_below_safety"`
	IsDangerLowest bool            `json:"is_danger_lowest"`
}

type CashFlowForecast struct {
	Currency               string             `json:"currency"`
	CurrentLiquidCash      float64            `json:"current_liquid_cash"`
	SafetyBuffer           float64            `json:"safety_buffer"`
	TimeframeDays          int                `json:"timeframe_days"` // 30, 60, 90
	HistoricalDailyBurn    float64            `json:"historical_daily_burn"`
	DailyDiscretionaryBurn float64            `json:"daily_discretionary_burn"`
	MonthlyRecurringIncome float64            `json:"monthly_recurring_income"`
	MonthlyRecurringSpend  float64            `json:"monthly_recurring_spend"`
	NetMonthlyBurn         float64            `json:"net_monthly_burn"` // total monthly expenses - total monthly income
	NetMonthlyBurnAbs      float64            `json:"net_monthly_burn_abs"`
	NetMonthlySurplus      float64            `json:"net_monthly_surplus"`
	RunwayDays             int                `json:"runway_days"` // -1 for infinite / net positive
	RunwayMonths           float64            `json:"runway_months"`
	RunwayStatus           string             `json:"runway_status"` // "infinite", "healthy", "caution", "warning", "critical"
	RunwayBadgeText        string             `json:"runway_badge_text"`
	StartingDate           string             `json:"starting_date"`
	EndingDate             string             `json:"ending_date"`
	LowestProjectedBalance float64            `json:"lowest_projected_balance"`
	LowestBalanceDate      string             `json:"lowest_balance_date"`
	DaysUntilSafetyBreach  int                `json:"days_until_safety_breach"` // -1 if safe throughout
	EndingProjectedBalance float64            `json:"ending_projected_balance"`
	TotalProjectedInflows  float64            `json:"total_projected_inflows"`
	TotalProjectedOutflows float64            `json:"total_projected_outflows"`
	NetProjectedChange     float64            `json:"net_projected_change"`
	Days                   []ForecastDayPoint `json:"days"`
	UpcomingEvents         []ForecastEvent    `json:"upcoming_events"`
	RecurringIncomes       []RecurringIncome  `json:"recurring_incomes"`
	ActiveSubscriptions    []Subscription     `json:"active_subscriptions"`
}

type WhatIfSimulationParams struct {
	TimeframeDays         int     `json:"timeframe_days"`          // 30, 60, 90
	DiscretionarySpendPct float64 `json:"discretionary_spend_pct"` // e.g. -20% or +30%
	IncomeChangeMonthly   float64 `json:"income_change_monthly"`   // e.g. +500 or -300
	PlannedExpenseAmount  float64 `json:"planned_expense_amount"`
	PlannedExpenseDate    string  `json:"planned_expense_date"` // YYYY-MM-DD
	PlannedExpenseTitle   string  `json:"planned_expense_title"`
	SafetyBufferOverride  float64 `json:"safety_buffer_override"`
	ExcludedSubIDs        []int   `json:"excluded_sub_ids"`
}

func (s *DBStore) GetCashFlowSettings(username string) (*CashFlowSettings, error) {

	var safetyBuffer, dailyBurn float64
	err := s.db.QueryRow(
		"SELECT safety_buffer, discretionary_daily_burn FROM cash_flow_settings WHERE username = ?",
		username,
	).Scan(&safetyBuffer, &dailyBurn)

	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil {
		return &CashFlowSettings{
			Username:               username,
			SafetyBuffer:           1000.0,
			DiscretionaryDailyBurn: 0.0,
		}, nil
	}

	return &CashFlowSettings{
		Username:               username,
		SafetyBuffer:           safetyBuffer,
		DiscretionaryDailyBurn: dailyBurn,
	}, nil
}

func (s *DBStore) SaveCashFlowSettings(username string, safetyBuffer, dailyBurn float64) error {

	if !validMoney(safetyBuffer) || safetyBuffer <= 0 {
		safetyBuffer = 1000.0
	}
	if !validMoney(dailyBurn) || dailyBurn < 0 {
		dailyBurn = 0.0
	}

	_, err := s.db.Exec(`
		INSERT INTO cash_flow_settings (username, safety_buffer, discretionary_daily_burn, updated_at)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(username) DO UPDATE SET
			safety_buffer = excluded.safety_buffer,
			discretionary_daily_burn = excluded.discretionary_daily_burn,
			updated_at = CURRENT_TIMESTAMP
	`, username, safetyBuffer, dailyBurn)

	return err
}

func (s *DBStore) CreateRecurringIncome(username, name, frequency, category string, amount float64, nextPayDate time.Time) (*RecurringIncome, error) {

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("income source name is required")
	}
	if !validPositiveMoney(amount) {
		return nil, fmt.Errorf("amount must be greater than zero")
	}

	frequency = strings.ToLower(strings.TrimSpace(frequency))
	switch frequency {
	case "weekly", "biweekly", "semi_monthly", "monthly":
	default:
		frequency = "monthly"
	}

	category = strings.TrimSpace(category)
	if category == "" {
		category = "salary"
	}

	if nextPayDate.IsZero() {
		nextPayDate = s.now(username)
	}

	res, err := s.db.Exec(
		"INSERT INTO recurring_incomes (username, name, amount, frequency, next_pay_date, category, status, created_at) VALUES (?, ?, ?, ?, ?, ?, 'active', CURRENT_TIMESTAMP)",
		username, name, amount, frequency, nextPayDate, category,
	)
	if err != nil {
		return nil, err
	}

	id, _ := res.LastInsertId()
	return &RecurringIncome{
		ID:          int(id),
		Username:    username,
		Name:        name,
		Amount:      amount,
		Frequency:   frequency,
		NextPayDate: nextPayDate,
		NextPayFmt:  nextPayDate.Format("2006-01-02"),
		Category:    category,
		Status:      "active",
		CreatedAt:   s.now(username),
	}, nil
}

func (s *DBStore) GetRecurringIncomes(username string) ([]RecurringIncome, error) {

	rows, err := s.db.Query(
		"SELECT id, username, name, amount, frequency, next_pay_date, category, status, created_at FROM recurring_incomes WHERE username = ? ORDER BY next_pay_date ASC",
		username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var incomes []RecurringIncome
	for rows.Next() {
		var inc RecurringIncome
		if err := rows.Scan(&inc.ID, &inc.Username, &inc.Name, &inc.Amount, &inc.Frequency, &inc.NextPayDate, &inc.Category, &inc.Status, &inc.CreatedAt); err != nil {
			return nil, err
		}
		inc.NextPayFmt = inc.NextPayDate.Format("2006-01-02")
		incomes = append(incomes, inc)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}

	if incomes == nil {
		incomes = []RecurringIncome{}
	}
	return incomes, nil
}

var errIncomeNotFound = errors.New("income not found")

func (s *DBStore) UpdateRecurringIncome(id int, username, name, frequency, category, status string, amount float64, nextPayDate time.Time) error {

	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("income source name is required")
	}
	if !validPositiveMoney(amount) {
		return fmt.Errorf("amount must be greater than zero")
	}

	frequency = strings.ToLower(strings.TrimSpace(frequency))
	switch frequency {
	case "weekly", "biweekly", "semi_monthly", "monthly":
	default:
		frequency = "monthly"
	}

	category = strings.TrimSpace(category)
	if category == "" {
		category = "salary"
	}

	status = strings.ToLower(strings.TrimSpace(status))
	if status != "paused" {
		status = "active"
	}

	res, err := s.db.Exec(
		"UPDATE recurring_incomes SET name = ?, amount = ?, frequency = ?, next_pay_date = ?, category = ?, status = ? WHERE id = ? AND username = ?",
		name, amount, frequency, nextPayDate, category, status, id, username,
	)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errIncomeNotFound
	}
	return nil
}

func (s *DBStore) DeleteRecurringIncome(id int, username string) error {

	_, err := s.db.Exec("DELETE FROM recurring_incomes WHERE id = ? AND username = ?", id, username)
	return err
}

func (s *DBStore) GenerateCashFlowForecast(username string, params WhatIfSimulationParams) (*CashFlowForecast, error) {
	currency := "₦"
	prof, _ := s.GetProfile(username)
	if prof != nil && prof.Currency != "" {
		currency = prof.Currency
	}

	timeframe := params.TimeframeDays
	if timeframe != 30 && timeframe != 60 && timeframe != 90 {
		timeframe = 30
	}

	// 1. Current Liquid Cash
	liquidCash := 0.0
	accounts, _ := s.GetAccounts(username)
	for _, acc := range accounts {
		if strings.ToLower(acc.Type) != "credit" {
			liquidCash += acc.CurrentBalance
		}
	}
	if len(accounts) == 0 || liquidCash <= 0 {
		var inc, exp float64
		_ = s.db.QueryRow("SELECT COALESCE(SUM(amount), 0) FROM transactions WHERE username = ? AND type = 'income'", username).Scan(&inc)
		_ = s.db.QueryRow("SELECT COALESCE(SUM(amount), 0) FROM transactions WHERE username = ? AND type = 'expense'", username).Scan(&exp)
		if (inc - exp) > 0 {
			liquidCash = inc - exp
		}
	}

	// 2. Settings & Safety Buffer
	cfg, _ := s.GetCashFlowSettings(username)
	safetyBuffer := cfg.SafetyBuffer
	if params.SafetyBufferOverride > 0 {
		safetyBuffer = params.SafetyBufferOverride
	}
	if safetyBuffer <= 0 {
		safetyBuffer = 1000.0
	}

	// 3. Historical Daily Discretionary Burn
	baseDailyBurn := 0.0
	if cfg.DiscretionaryDailyBurn > 0 {
		baseDailyBurn = cfg.DiscretionaryDailyBurn
	} else {
		now := s.now(username)
		thirtyDaysAgo := now.AddDate(0, 0, -30)
		var past30Spent float64
		// Bill payments are left out: active bills are projected separately below.
		// PaySubscription marks them with this note.
		if err := s.db.QueryRow(`SELECT COALESCE(SUM(amount), 0) FROM transactions
			WHERE username = ? AND type = 'expense' AND is_transfer = 0 AND date >= ?
			AND COALESCE(note, '') NOT LIKE '% (weekly bill)'
			AND COALESCE(note, '') NOT LIKE '% (monthly bill)'
			AND COALESCE(note, '') NOT LIKE '% (yearly bill)'`, username, thirtyDaysAgo).Scan(&past30Spent); err != nil {
			return nil, err
		}
		baseDailyBurn = past30Spent / 30.0
	}

	dailyDiscretionaryBurn := baseDailyBurn * (1.0 + params.DiscretionarySpendPct/100.0)
	if dailyDiscretionaryBurn < 0 {
		dailyDiscretionaryBurn = 0
	}

	// 4. Setup Simulation Timeline Bounds
	now := s.now(username)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	endDate := today.AddDate(0, 0, timeframe)

	excludedSubs := make(map[int]bool)
	for _, id := range params.ExcludedSubIDs {
		excludedSubs[id] = true
	}

	var allEvents []ForecastEvent

	// 5. Project Recurring Incomes
	incomes, _ := s.GetRecurringIncomes(username)
	monthlyRecurringIncome := 0.0
	for _, inc := range incomes {
		if inc.Status != "active" {
			continue
		}

		// Calculate monthly equivalent
		switch inc.Frequency {
		case "weekly":
			monthlyRecurringIncome += inc.Amount * 52.0 / 12.0
		case "biweekly":
			monthlyRecurringIncome += inc.Amount * 26.0 / 12.0
		case "semi_monthly":
			monthlyRecurringIncome += inc.Amount * 2.0
		default: // "monthly"
			monthlyRecurringIncome += inc.Amount
		}

		payDate := time.Date(inc.NextPayDate.Year(), inc.NextPayDate.Month(), inc.NextPayDate.Day(), 0, 0, 0, 0, time.Local)
		for payDate.Before(today) {
			switch inc.Frequency {
			case "weekly":
				payDate = payDate.AddDate(0, 0, 7)
			case "biweekly":
				payDate = payDate.AddDate(0, 0, 14)
			case "semi_monthly":
				payDate = payDate.AddDate(0, 0, 15)
			default:
				payDate = payDate.AddDate(0, 1, 0)
			}
		}

		for !payDate.After(endDate) {
			allEvents = append(allEvents, ForecastEvent{
				Date:        payDate.Format("2006-01-02"),
				DisplayDate: payDate.Format("Jan 02"),
				Title:       inc.Name,
				Type:        "income",
				Amount:      inc.Amount,
				Category:    inc.Category,
				Color:       "#10B981",
				SourceID:    inc.ID,
			})

			switch inc.Frequency {
			case "weekly":
				payDate = payDate.AddDate(0, 0, 7)
			case "biweekly":
				payDate = payDate.AddDate(0, 0, 14)
			case "semi_monthly":
				payDate = payDate.AddDate(0, 0, 15)
			default:
				payDate = payDate.AddDate(0, 1, 0)
			}
		}
	}
	monthlyRecurringIncome += params.IncomeChangeMonthly
	if monthlyRecurringIncome < 0 {
		monthlyRecurringIncome = 0
	}

	// 6. Project Subscriptions
	subs, _ := s.GetSubscriptions(username)
	monthlyRecurringSpend := 0.0
	var activeSubs []Subscription
	for _, sub := range subs {
		if sub.Status != "active" {
			continue
		}
		activeSubs = append(activeSubs, sub)
		if excludedSubs[sub.ID] {
			continue
		}

		switch strings.ToLower(sub.BillingCycle) {
		case "weekly":
			monthlyRecurringSpend += sub.Amount * 52.0 / 12.0
		case "yearly":
			monthlyRecurringSpend += sub.Amount / 12.0
		default: // "monthly"
			monthlyRecurringSpend += sub.Amount
		}

		dueDate := time.Date(sub.NextDueDate.Year(), sub.NextDueDate.Month(), sub.NextDueDate.Day(), 0, 0, 0, 0, time.Local)
		for dueDate.Before(today) {
			switch strings.ToLower(sub.BillingCycle) {
			case "weekly":
				dueDate = dueDate.AddDate(0, 0, 7)
			case "yearly":
				dueDate = dueDate.AddDate(1, 0, 0)
			default:
				dueDate = dueDate.AddDate(0, 1, 0)
			}
		}

		for !dueDate.After(endDate) {
			allEvents = append(allEvents, ForecastEvent{
				Date:        dueDate.Format("2006-01-02"),
				DisplayDate: dueDate.Format("Jan 02"),
				Title:       sub.Name,
				Type:        "subscription",
				Amount:      sub.Amount,
				Category:    sub.Category,
				Color:       "#8B5CF6",
				SourceID:    sub.ID,
			})

			switch strings.ToLower(sub.BillingCycle) {
			case "weekly":
				dueDate = dueDate.AddDate(0, 0, 7)
			case "yearly":
				dueDate = dueDate.AddDate(1, 0, 0)
			default:
				dueDate = dueDate.AddDate(0, 1, 0)
			}
		}
	}
	totalMonthlyExpenses := monthlyRecurringSpend + (dailyDiscretionaryBurn * 30.0)

	// 7. Project Debts & Loans
	debts, _, _ := s.GetDebts(username)
	for _, d := range debts {
		if d.Status == "paid" || d.DueDate == nil {
			continue
		}
		due := time.Date(d.DueDate.Year(), d.DueDate.Month(), d.DueDate.Day(), 0, 0, 0, 0, time.Local)
		remaining := d.Amount - d.AmountPaid
		if remaining <= 0 {
			continue
		}

		if (due.Equal(today) || due.After(today)) && !due.After(endDate) {
			if d.Type == "i_owe" {
				allEvents = append(allEvents, ForecastEvent{
					Date:        due.Format("2006-01-02"),
					DisplayDate: due.Format("Jan 02"),
					Title:       "Debt Due: " + d.PersonName,
					Type:        "debt_payment",
					Amount:      remaining,
					Category:    "Debt Repayment",
					Color:       "#EF4444",
					SourceID:    d.ID,
				})
			} else {
				allEvents = append(allEvents, ForecastEvent{
					Date:        due.Format("2006-01-02"),
					DisplayDate: due.Format("Jan 02"),
					Title:       "Loan Due: " + d.PersonName,
					Type:        "debt_collection",
					Amount:      remaining,
					Category:    "Loan Receivable",
					Color:       "#3B82F6",
					SourceID:    d.ID,
				})
			}
		}
	}

	// 8. What-If Planned Expense
	if params.PlannedExpenseAmount > 0 && params.PlannedExpenseDate != "" {
		if pDate, err := time.Parse("2006-01-02", params.PlannedExpenseDate); err == nil {
			if (pDate.Equal(today) || pDate.After(today)) && !pDate.After(endDate) {
				title := params.PlannedExpenseTitle
				if title == "" {
					title = "Planned Purchase"
				}
				allEvents = append(allEvents, ForecastEvent{
					Date:        params.PlannedExpenseDate,
					DisplayDate: pDate.Format("Jan 02"),
					Title:       title,
					Type:        "planned_expense",
					Amount:      params.PlannedExpenseAmount,
					Category:    "What-If Simulation",
					Icon:        "",
					Color:       "#F59E0B",
				})
			}
		}
	}

	// Sort events chronologically
	sort.Slice(allEvents, func(i, j int) bool {
		if allEvents[i].Date != allEvents[j].Date {
			return allEvents[i].Date < allEvents[j].Date
		}
		return allEvents[i].Type < allEvents[j].Type
	})

	eventsByDate := make(map[string][]ForecastEvent)
	for _, ev := range allEvents {
		eventsByDate[ev.Date] = append(eventsByDate[ev.Date], ev)
	}

	// 9. Day-by-Day Balance Simulation
	dayPoints := make([]ForecastDayPoint, timeframe)
	curBal := liquidCash
	lowestBal := liquidCash
	lowestDate := today.Format("2006-01-02")
	daysUntilBreach := -1
	totalInflows := 0.0
	totalOutflows := 0.0

	for i := 0; i < timeframe; i++ {
		date := today.AddDate(0, 0, i)
		dateStr := date.Format("2006-01-02")
		evs := eventsByDate[dateStr]

		dayIn := 0.0
		dayOut := 0.0
		for _, ev := range evs {
			if ev.Type == "income" || ev.Type == "debt_collection" {
				dayIn += ev.Amount
			} else {
				dayOut += ev.Amount
			}
		}

		// Add daily discretionary spending
		dayOut += dailyDiscretionaryBurn

		// Apply monthly income adjustment daily
		if params.IncomeChangeMonthly > 0 {
			dayIn += (params.IncomeChangeMonthly / 30.0)
		} else if params.IncomeChangeMonthly < 0 {
			dayOut += (-params.IncomeChangeMonthly / 30.0)
		}

		openBal := curBal
		net := dayIn - dayOut
		closeBal := openBal + net
		curBal = closeBal

		totalInflows += dayIn
		totalOutflows += dayOut

		isBelow := closeBal < safetyBuffer
		if isBelow && daysUntilBreach == -1 {
			daysUntilBreach = i
		}
		if closeBal < lowestBal {
			lowestBal = closeBal
			lowestDate = dateStr
		}

		dayPoints[i] = ForecastDayPoint{
			Date:           dateStr,
			DisplayDate:    date.Format("Jan 02"),
			DayIndex:       i,
			DayOfWeek:      date.Format("Mon"),
			OpeningBalance: openBal,
			ClosingBalance: closeBal,
			Inflows:        dayIn,
			Outflows:       dayOut,
			NetChange:      net,
			Events:         evs,
			IsBelowSafety:  isBelow,
		}
	}

	for i := range dayPoints {
		if dayPoints[i].Date == lowestDate {
			dayPoints[i].IsDangerLowest = true
		}
	}

	// 10. Cash Runway Calculation
	netMonthlyBurn := totalMonthlyExpenses - monthlyRecurringIncome
	runwayDays := -1
	runwayMonths := 999.0
	runwayStatus := "infinite"
	runwayBadge := "Safe / Net Positive"

	if netMonthlyBurn > 0 {
		dailyBurn := netMonthlyBurn / 30.0
		if dailyBurn > 0 {
			if liquidCash > 0 {
				runwayDays = int(liquidCash / dailyBurn)
			} else {
				runwayDays = 0
			}
		}
		runwayMonths = float64(runwayDays) / 30.0
		if runwayDays > 180 {
			runwayStatus = "healthy"
			runwayBadge = fmt.Sprintf("%d Days (%.1f Mos)", runwayDays, runwayMonths)
		} else if runwayDays >= 90 {
			runwayStatus = "caution"
			runwayBadge = fmt.Sprintf("%d Days Runway", runwayDays)
		} else if runwayDays >= 30 {
			runwayStatus = "warning"
			runwayBadge = fmt.Sprintf("%d Days Runway", runwayDays)
		} else {
			runwayStatus = "critical"
			runwayBadge = fmt.Sprintf("Critical: %d Days", runwayDays)
		}
	}

	forecast := &CashFlowForecast{
		Currency:               currency,
		CurrentLiquidCash:      liquidCash,
		SafetyBuffer:           safetyBuffer,
		TimeframeDays:          timeframe,
		HistoricalDailyBurn:    baseDailyBurn,
		DailyDiscretionaryBurn: dailyDiscretionaryBurn,
		MonthlyRecurringIncome: monthlyRecurringIncome,
		MonthlyRecurringSpend:  totalMonthlyExpenses,
		NetMonthlyBurn:         netMonthlyBurn,
		NetMonthlyBurnAbs:      math.Abs(netMonthlyBurn),
		NetMonthlySurplus:      math.Max(0, -netMonthlyBurn),
		RunwayDays:             runwayDays,
		RunwayMonths:           runwayMonths,
		RunwayStatus:           runwayStatus,
		RunwayBadgeText:        runwayBadge,
		StartingDate:           today.Format("2006-01-02"),
		EndingDate:             endDate.Format("2006-01-02"),
		LowestProjectedBalance: lowestBal,
		LowestBalanceDate:      lowestDate,
		DaysUntilSafetyBreach:  daysUntilBreach,
		EndingProjectedBalance: curBal,
		TotalProjectedInflows:  totalInflows,
		TotalProjectedOutflows: totalOutflows,
		NetProjectedChange:     curBal - liquidCash,
		Days:                   dayPoints,
		UpcomingEvents:         allEvents,
		RecurringIncomes:       incomes,
		ActiveSubscriptions:    activeSubs,
	}

	return forecast, nil
}

// ─── AI Assistant Settings Methods ─────────────────────────────────────────

// offline reports whether the user chose to keep the assistant on this server.
func (a *AISettings) offline() bool {
	return a != nil && strings.EqualFold(strings.TrimSpace(a.Provider), "local")
}

// GetAISettings returns the saved settings, or the "hybrid" default for a user
// who has never saved any. Other errors are returned: treating them as "hybrid"
// could send an offline user's data to a remote model.
func (s *DBStore) GetAISettings(username string) (*AISettings, error) {
	var provider, apiKey, model string
	err := s.db.QueryRow(
		"SELECT provider, api_key, model FROM ai_settings WHERE username = ?",
		username,
	).Scan(&provider, &apiKey, &model)

	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil {
		return &AISettings{
			Username: username,
			Provider: "hybrid",
			APIKey:   "",
			Model:    "",
		}, nil
	}

	return &AISettings{
		Username: username,
		Provider: provider,
		APIKey:   apiKey,
		Model:    model,
	}, nil
}

// SaveAISettings stores the shared AI provider configuration. The legacy
// auto_save column (a quick-save feature that no longer exists) stays in the
// schema — migrations are additive-only — and is written as 0.
func (s *DBStore) SaveAISettings(username, provider, apiKey, model string) error {
	if provider == "" {
		provider = "hybrid"
	}
	_, err := s.db.Exec(`
		INSERT INTO ai_settings (username, provider, api_key, model, auto_save, updated_at)
		VALUES (?, ?, ?, ?, 0, CURRENT_TIMESTAMP)
		ON CONFLICT(username) DO UPDATE SET
			provider = excluded.provider,
			api_key = excluded.api_key,
			model = excluded.model,
			auto_save = 0,
			updated_at = CURRENT_TIMESTAMP
	`, username, provider, apiKey, model)
	return err
}
