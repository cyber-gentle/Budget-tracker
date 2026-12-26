package app

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ─── Password reset ─────────────────────────────────────────────────────────

const passwordResetTTL = 10 * time.Minute

var (
	errResetInvalid  = errors.New("this reset link is invalid or has expired, please request a new one")
	errWrongPassword = errors.New("password is incorrect")
)

// hashResetToken lets the database hold only a digest, so a leaked copy of it
// can't be used to take over accounts.
func hashResetToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreatePasswordReset issues a single-use token for the account with this
// email, replacing any earlier one. It returns "" when there is no such account.
func (s *DBStore) CreatePasswordReset(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return "", nil
	}
	var username string
	err := s.db.QueryRow("SELECT username FROM users WHERE LOWER(email) = ?", email).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	token, err := generateToken()
	if err != nil {
		return "", err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM password_resets WHERE username = ?", username); err != nil {
		return "", err
	}
	if _, err := tx.Exec("INSERT INTO password_resets (token_hash, username, expires_at) VALUES (?, ?, ?)",
		hashResetToken(token), username, time.Now().Add(passwordResetTTL).Unix()); err != nil {
		return "", err
	}
	return token, tx.Commit()
}

// ResetPassword uses up a reset token, sets the new password and signs out
// every existing session.
func (s *DBStore) ResetPassword(token, newPass string) error {
	if len(newPass) < 6 {
		return fmt.Errorf("new password must be at least 6 characters")
	}
	hash, err := createPasswordHash(newPass)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Deleting and reading the token in one statement means two simultaneous
	// requests can't both use it.
	var username string
	err = tx.QueryRow("DELETE FROM password_resets WHERE token_hash = ? AND expires_at > ? RETURNING username",
		hashResetToken(token), time.Now().Unix()).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return errResetInvalid
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE users SET password = ? WHERE username = ?", hash, username); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM sessions WHERE username = ?", username); err != nil {
		return err
	}
	return tx.Commit()
}

// mailSender delivers one email, as plain text and as a designed version.
type mailSender func(to, subject, text, html string) error

// mailFromEnv returns nil unless SMTP_HOST and MAIL_FROM are set.
func mailFromEnv() mailSender {
	host, from := strings.TrimSpace(os.Getenv("SMTP_HOST")), strings.TrimSpace(os.Getenv("MAIL_FROM"))
	if host == "" || from == "" {
		return nil
	}
	port := strings.TrimSpace(os.Getenv("SMTP_PORT"))
	if port == "" {
		port = "587"
	}
	user, pass := os.Getenv("SMTP_USERNAME"), os.Getenv("SMTP_PASSWORD")
	return func(to, subject, text, html string) error {
		return sendMail(host, port, user, pass, from, to, subject, text, html)
	}
}

// mailBody packs both versions of an email; the reader's app shows the last one it
// supports. Quoted-printable keeps lines within what mail servers accept.
func mailBody(text, html string) (contentType string, body []byte, err error) {
	var buf bytes.Buffer
	parts := multipart.NewWriter(&buf)
	for _, p := range []struct{ kind, content string }{{"text/plain", text}, {"text/html", html}} {
		w, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Type": {p.kind + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return "", nil, err
		}
		q := quotedprintable.NewWriter(w)
		if _, err := q.Write([]byte(p.content)); err != nil {
			return "", nil, err
		}
		if err := q.Close(); err != nil {
			return "", nil, err
		}
	}
	if err := parts.Close(); err != nil {
		return "", nil, err
	}
	return `multipart/alternative; boundary="` + parts.Boundary() + `"`, buf.Bytes(), nil
}

func sendMail(host, port, user, pass, from, to, subject, text, html string) error {
	// Parsing rejects line breaks, which could otherwise add headers or recipients.
	fromAddr, err := mail.ParseAddress(from)
	if err != nil {
		return fmt.Errorf("MAIL_FROM: %w", err)
	}
	toAddr, err := mail.ParseAddress(to)
	if err != nil {
		return fmt.Errorf("recipient: %w", err)
	}
	contentType, body, err := mailBody(text, html)
	if err != nil {
		return err
	}

	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 10*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return err
	}
	tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	encrypted := port == "465" // this port starts in TLS; others upgrade with STARTTLS
	if encrypted {
		conn = tls.Client(conn, tlsConfig)
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if !encrypted {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsConfig); err != nil {
				return err
			}
		} else if !isLoopbackHost(host) {
			return errors.New("mail server doesn't support encryption, refusing to send a reset link in the clear")
		}
	}
	if user != "" {
		if err := c.Auth(smtp.PlainAuth("", user, pass, host)); err != nil {
			return err
		}
	}
	if err := c.Mail(fromAddr.Address); err != nil {
		return err
	}
	if err := c.Rcpt(toAddr.Address); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: %s\r\n\r\n%s\r\n",
		fromAddr, toAddr, subject, time.Now().Format(time.RFC1123Z), contentType, body)
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// appBaseURL is the public address used in emails. It must be configured: a
// request's Host header can be forged, which would send the link elsewhere.
func appBaseURL() string {
	raw := strings.TrimRight(strings.TrimSpace(os.Getenv("APP_BASE_URL")), "/")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
		return ""
	}
	return raw
}

func (app *App) passwordResetEnabled() bool { return app.sendMail != nil && appBaseURL() != "" }

func (app *App) HandleForgotPasswordPage(w http.ResponseWriter, r *http.Request) {
	app.renderTemplate(w, "forgot-password.html", map[string]any{"Enabled": app.passwordResetEnabled()})
}

func (app *App) HandleResetPasswordPage(w http.ResponseWriter, r *http.Request) {
	app.renderTemplate(w, "reset-password.html", nil)
}

const resetMinutes = int(passwordResetTTL / time.Minute)

// resetEmail writes the recovery email in both versions.
func (app *App) resetEmail(link string) (text, html string, err error) {
	var b bytes.Buffer
	if err := app.Tmpl.ExecuteTemplate(&b, "email-reset.html", map[string]any{"Link": link, "Minutes": resetMinutes}); err != nil {
		return "", "", err
	}
	text = fmt.Sprintf(`Hello,

We received a request to reset the password associated with your Spendly account.

To proceed, use the secure link below to create a new password:

%s

Important security information
- This link is valid for one use only.
- It expires in %d minutes.
- Once your password has been reset, you will be signed out of all active sessions.

If you did not initiate this request, you can safely disregard this email. No changes have been made to your account, and your current password remains unchanged.

Regards,
The Spendly Team

---

Security Notice: For your protection, never share this link or your password with anyone. Spendly will never request your password via email.`, link, resetMinutes)
	return text, b.String(), nil
}

func (app *App) HandleForgotPasswordAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !app.passwordResetEnabled() {
		jsonError(w, "password reset by email isn't set up on this server", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		jsonError(w, "please enter a valid email address", http.StatusBadRequest)
		return
	}
	// Per address as well, so one inbox can't be flooded from many places.
	if !app.resetLimiter.Allow("ip:"+GetClientIP(r)) || !app.resetLimiter.Allow("email:"+email) {
		jsonError(w, "too many reset requests, please try again later", http.StatusTooManyRequests)
		return
	}
	token, err := app.DB.CreatePasswordReset(email)
	if err != nil {
		log.Printf("password reset failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	if token != "" {
		// The token sits after "#", which browsers never send to servers, so it
		// stays out of access logs and Referer headers.
		text, html, err := app.resetEmail(appBaseURL() + "/reset-password#token=" + token)
		if err == nil {
			err = app.sendMail(email, "Reset your Spendly password", text, html)
		}
		if err != nil {
			log.Printf("password reset email failed: %v", err)
			jsonError(w, "we couldn't send the email, please try again in a few minutes", http.StatusBadGateway)
			return
		}
	}
	jsonOK(w, map[string]string{"message": fmt.Sprintf("If an account uses that email, a reset link is on its way. It works for %d minutes.", resetMinutes)})
}

func (app *App) HandleResetPasswordAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !app.loginLimiter.Allow(GetClientIP(r)) {
		jsonError(w, "too many attempts, please try again in a minute", http.StatusTooManyRequests)
		return
	}
	var req struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if len(req.Password) < 6 {
		jsonError(w, "new password must be at least 6 characters", http.StatusBadRequest)
		return
	}
	if err := app.DB.ResetPassword(req.Token, req.Password); err != nil {
		if errors.Is(err, errResetInvalid) {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		log.Printf("password reset failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	jsonOK(w, map[string]string{"redirect": "/login?reset=1"})
}

// ─── Account deletion ───────────────────────────────────────────────────────

// userTables lists every table holding a user's rows, keyed by username. A test
// fails when a new table with a username column is missing here.
var userTables = []string{
	"transactions", "budgets", "debts", "subscriptions", "goal_contributions", "goals",
	"categories", "account_transfers", "accounts", "split_participants", "splits",
	"custom_assets_liabilities", "net_worth_snapshots", "receipts", "receipt_files", "recurring_incomes",
	"cash_flow_settings", "ai_settings", "assistant_memories", "assistant_prefs",
	"offline_ledger_wallet_refs", "offline_capture_posts", "offline_capture_profiles", "password_resets", "sessions", "users",
}

// DeleteUser permanently removes the user and all their data after checking
// their password.
func (s *DBStore) DeleteUser(username, password string) error {
	var stored string
	if err := s.db.QueryRow("SELECT password FROM users WHERE username = ?", username).Scan(&stored); err != nil {
		return err
	}
	if ok, _ := verifyPassword(stored, password); !ok {
		return errWrongPassword
	}
	receipts, _, err := s.GetReceipts(username)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range userTables {
		if _, err := tx.Exec("DELETE FROM "+table+" WHERE username = ?", username); err != nil {
			return fmt.Errorf("delete from %s: %w", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, r := range receipts {
		if !strings.HasPrefix(r.FilePath, "/uploads/receipts/") {
			continue
		}
		name := filepath.Base(r.FilePath)
		if err := os.Remove(filepath.Join("uploads", "receipts", name)); err != nil && !os.IsNotExist(err) {
			log.Printf("account deletion left receipt file %s: %v", name, err)
		}
	}
	return nil
}

func (app *App) HandleDeleteUserAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// A stolen session must not allow guessing the password without limit.
	if !app.loginLimiter.Allow("delete:" + username) {
		jsonError(w, "too many attempts, please try again in a minute", http.StatusTooManyRequests)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := app.DB.DeleteUser(username, req.Password); err != nil {
		if errors.Is(err, errWrongPassword) {
			jsonError(w, err.Error(), http.StatusForbidden)
			return
		}
		log.Printf("account deletion failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "session", Value: "", Path: "/", MaxAge: -1})
	jsonOK(w, map[string]string{"redirect": "/"})
}
