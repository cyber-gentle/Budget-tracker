package app

import (
	"bytes"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed templates/*
var embeddedFS embed.FS

// App holds the shared application state and routing.
type App struct {
	DB            *DBStore
	Tmpl          *template.Template
	Mux           *http.ServeMux
	loginLimiter  *IPRateLimiter
	signupLimiter *IPRateLimiter
	// assistantLimiter is keyed by username, not IP: it meters the shared free AI key per account.
	assistantLimiter *IPRateLimiter
	// receiptLimiter is keyed by username: each scan can store up to 10 MiB.
	receiptLimiter *IPRateLimiter
	resetLimiter   *IPRateLimiter
	sendMail       mailSender // nil when email is not configured
	assets         *assetStore
	handler        http.Handler // Mux wrapped with response compression
}

// allowedExtensionOrigins returns the explicitly allowlisted browser-extension
// origins (full origins, comma-separated: ALLOWED_EXTENSION_ORIGINS=chrome-extension://abc).
// Extensions must be named individually: a scheme wildcard would let ANY
// installed extension make credentialed cross-origin requests on behalf of the
// signed-in user.
func allowedExtensionOrigins() []string {
	var out []string
	for _, o := range strings.Split(os.Getenv("ALLOWED_EXTENSION_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// isAllowedOrigin validates if an origin is permitted for CORS.
func isAllowedOrigin(origin, host string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	// Allow browser extensions only when explicitly allowlisted (full origins,
	// comma-separated: ALLOWED_EXTENSION_ORIGINS=chrome-extension://abc,moz-extension://xyz).
	// A scheme wildcard here would let ANY installed extension make credentialed
	// cross-origin requests to every /api/ route on behalf of the signed-in user.
	if u.Scheme == "chrome-extension" || u.Scheme == "moz-extension" {
		for _, allowed := range allowedExtensionOrigins() {
			if strings.EqualFold(allowed, origin) {
				return true
			}
		}
		return false
	}
	// Allow same host
	if u.Host == host {
		return true
	}
	// Loopback origins only while the server itself is local; otherwise any local
	// dev server on the visitor's machine could read their data with credentials.
	hostname := u.Hostname()
	if isLoopbackHost(hostname) && isLoopbackHost(hostOnly(host)) {
		return true
	}
	if hostname == "spendly.app" || strings.HasSuffix(hostname, ".spendly.app") {
		return true
	}
	// Extra exact origins (e.g. a custom domain), comma-separated: ALLOWED_ORIGINS=https://a.com,https://b.com
	for _, allowed := range strings.Split(os.Getenv("ALLOWED_ORIGINS"), ",") {
		if allowed = strings.TrimSpace(allowed); allowed != "" && strings.EqualFold(allowed, origin) {
			return true
		}
	}
	return false
}

func isLoopbackHost(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "0.0.0.0" || h == "::1"
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

// setSessionCookie sets an HttpOnly session cookie, marking Secure when on HTTPS.
func (app *App) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	isSecure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	http.SetCookie(w, &http.Cookie{
		Name:     "session",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   7 * 86400,
	})
}

// NewApp creates an App, parses templates, and registers all routes.
func NewApp(db *DBStore) *App {
	staticFS, err := fs.Sub(embeddedFS, "templates")
	if err != nil {
		log.Fatalf("failed to create static sub fs: %v", err)
	}
	assets, err := newAssetStore(staticFS)
	if err != nil {
		log.Fatalf("failed to index static assets: %v", err)
	}

	funcMap := template.FuncMap{
		"asset":        assets.url,
		"formatMoney":  formatMoney,
		"formatAmount": formatAmount,
		"layout":       layoutData,
		"comma": func(n any) string {
			switch v := n.(type) {
			case int:
				return comma(int64(v))
			case int64:
				return comma(v)
			case float64:
				return formatAmount(v)
			default:
				return fmt.Sprintf("%v", v)
			}
		},
	}
	tmpl := template.Must(template.New("").Funcs(funcMap).ParseFS(embeddedFS, "templates/html/*.html"))

	app := &App{
		DB:               db,
		Tmpl:             tmpl,
		Mux:              http.NewServeMux(),
		loginLimiter:     NewSharedRateLimiter(db, "login", 20, time.Minute),        // max 20 failed logins per minute per IP
		signupLimiter:    NewSharedRateLimiter(db, "signup", 10, 10*time.Minute),    // max 10 signups per 10 minutes per IP
		assistantLimiter: NewSharedRateLimiter(db, "assistant", 30, 10*time.Minute), // max 30 assistant messages per 10 minutes per user
		receiptLimiter:   NewSharedRateLimiter(db, "receipt", 30, 10*time.Minute),   // max 30 receipt scans per 10 minutes per user
		resetLimiter:     NewSharedRateLimiter(db, "reset", 5, time.Hour),           // max 5 reset emails per hour per IP and per address
		sendMail:         mailFromEnv(),
		assets:           assets,
	}
	app.handler = withGzip(app.Mux)

	// Hourly janitor: expired sessions are otherwise only removed lazily when
	// their owner happens to request something, so the sessions table grows
	// unboundedly. Lives for the process lifetime, like the limiters.
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			if n, err := db.CleanupExpiredSessions(); err != nil {
				log.Printf("session cleanup failed: %v", err)
			} else if n > 0 {
				log.Printf("session cleanup: removed %d expired sessions", n)
			}
		}
	}()

	app.routes()
	return app
}

// ServeHTTP delegates to the internal mux with strict security headers and validated CORS origin.
func (app *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin != "" {
		if !isAllowedOrigin(origin, r.Host) {
			http.Error(w, "forbidden cross-origin request", http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With, session")
		w.Header().Set("Access-Control-Max-Age", "86400")
	}

	// Security Defense Headers
	w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-XSS-Protection", "1; mode=block")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("Permissions-Policy", "camera=(self), microphone=(self), geolocation=(), payment=()")
	// Only explicitly allowlisted extensions may frame the app (scheme
	// wildcards would let any extension embed it — clickjacking surface).
	csp := "frame-ancestors 'self'"
	for _, o := range allowedExtensionOrigins() {
		csp += " " + o
	}
	// Defense in depth: pages still rely on inline scripts and handlers
	// ('unsafe-inline'), but scripts may only be fetched from the app itself
	// and the pinned CDNs (Chart.js, Tesseract), objects and base URIs are
	// locked down, and forms may only post back to the app.
	// tessdata.projectnaptha.com serves Tesseract's OCR language data;
	// blob: is how tesseract.js wraps its cross-origin worker.
	// 'wasm-unsafe-eval' lets the receipt reader (WebAssembly) start; it does not
	// allow eval() of JavaScript.
	csp += "; default-src 'self'; script-src 'self' https://cdn.jsdelivr.net blob: 'unsafe-inline' 'wasm-unsafe-eval'; worker-src 'self' https://cdn.jsdelivr.net blob:; connect-src 'self' https://cdn.jsdelivr.net https://tessdata.projectnaptha.com; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self'; form-action 'self'; object-src 'none'; base-uri 'self'"
	w.Header().Set("Content-Security-Policy", csp+";")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Global request-body cap (see maxRequestBodyBytes).
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	app.handler.ServeHTTP(w, r)
}

func (app *App) routes() {
	// Static assets from the embedded templates folder (versioned, cacheable)
	app.Mux.Handle("/static/", app.assets)

	// Uploaded receipts & documents storage
	// 0700: only the app user reads/writes; files are served through the
	// authenticated HandleReceiptFile handler.
	app.Mux.HandleFunc("/uploads/", app.HandleReceiptFile)

	// Favicon
	app.Mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		data, err := embeddedFS.ReadFile("templates/assets/imgs/favicon.svg")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(data)
	})

	app.pwaRoutes()

	// Pages
	app.Mux.HandleFunc("/", app.HandleHome)
	app.Mux.HandleFunc("/login", app.HandleLogin)
	app.Mux.HandleFunc("/sign-up", app.HandleSignUp)
	app.Mux.HandleFunc("/forgot-password", app.HandleForgotPasswordPage)
	app.Mux.HandleFunc("/reset-password", app.HandleResetPasswordPage)
	app.Mux.HandleFunc("/dashboard", app.withData(app.HandleDashboard, "/api/categories", "/api/tags", "/api/accounts", "/api/analytics", "/api/budgets/smart", "/api/transactions?limit=3"))
	app.Mux.HandleFunc("/transactions", app.withData(app.HandleTransactionsPage, "/api/accounts", "/api/categories", "/api/transactions"))
	app.Mux.HandleFunc("/debts", app.withData(app.HandleDebts, "/api/accounts", "/api/debts", "/api/splits", "/api/settlements"))
	app.Mux.HandleFunc("/subscriptions", app.withData(app.HandleSubscriptionsPage, "/api/subscriptions"))
	app.Mux.HandleFunc("/goals", app.withData(app.HandleGoalsPage, "/api/goals"))
	app.Mux.HandleFunc("/reports", app.withData(app.HandleReportsPage, "/api/accounts", "/api/categories", "/api/budgets/smart", "/api/reports?timeframe=this_month"))
	app.Mux.HandleFunc("/net-worth", app.withData(app.HandleNetWorthPage, "/api/net-worth"))
	app.Mux.HandleFunc("/receipts", app.HandleReceiptsPage)
	app.Mux.HandleFunc("/forecast", app.HandleForecastPage)

	// Auth APIs
	app.Mux.HandleFunc("/api/signup", app.HandleSignupAPI)
	app.Mux.HandleFunc("/api/login", app.HandleLoginAPI)
	app.Mux.HandleFunc("/api/logout", app.HandleLogoutAPI)
	app.Mux.HandleFunc("/api/password/forgot", app.HandleForgotPasswordAPI)
	app.Mux.HandleFunc("/api/password/reset", app.HandleResetPasswordAPI)
	app.Mux.HandleFunc("/api/user/delete", app.HandleDeleteUserAPI)

	// Transaction APIs
	app.Mux.HandleFunc("/api/transactions", app.HandleTransactions)
	app.Mux.HandleFunc("/api/transactions/", app.HandleTransactionByID)

	// Debts & IOUs APIs
	app.Mux.HandleFunc("/api/debts", app.HandleDebtsAPI)
	app.Mux.HandleFunc("/api/debts/", app.HandleDebtByID)

	// Split Expenses & Shared IOUs APIs
	app.Mux.HandleFunc("/api/splits", app.HandleSplitsAPI)
	app.Mux.HandleFunc("/api/splits/", app.HandleSplitByID)

	// Settlement Calculator & Mutual Netting APIs
	app.Mux.HandleFunc("/api/settlements", app.HandleSettlementOverviewAPI)
	app.Mux.HandleFunc("/api/settlements/settle", app.HandleSettleContactDebtsAPI)

	// Subscriptions & Recurring Bills APIs
	app.Mux.HandleFunc("/api/subscriptions", app.HandleSubscriptionsAPI)
	app.Mux.HandleFunc("/api/subscriptions/", app.HandleSubscriptionByID)

	// Savings Goals & Virtual Pots APIs
	app.Mux.HandleFunc("/api/goals", app.HandleGoalsAPI)
	app.Mux.HandleFunc("/api/goals/", app.HandleGoalByID)

	// Custom Categories & Tags APIs
	app.Mux.HandleFunc("/api/categories", app.HandleCategoriesAPI)
	app.Mux.HandleFunc("/api/categories/", app.HandleCategoryByID)
	app.Mux.HandleFunc("/api/tags", app.HandleTagsAPI)

	// Multi-Account & Wallet APIs
	app.Mux.HandleFunc("/api/accounts", app.HandleAccountsAPI)
	app.Mux.HandleFunc("/api/accounts/transfer", app.HandleAccountTransferAPI)
	app.Mux.HandleFunc("/api/accounts/transfers", app.HandleAccountTransfersListAPI)
	app.Mux.HandleFunc("/api/accounts/", app.HandleAccountByID)

	// Budgets, Analytics, Reports, Export, Currency APIs
	app.Mux.HandleFunc("/api/budgets", app.HandleBudgets)
	app.Mux.HandleFunc("/api/budgets/smart", app.HandleSmartBudgetsAPI)
	app.Mux.HandleFunc("/api/notifications", app.HandleNotificationsAPI)
	app.Mux.HandleFunc("/api/budgets/auto-503020", app.HandleAuto503020API)
	app.Mux.HandleFunc("/api/analytics", app.HandleAnalytics)
	app.Mux.HandleFunc("/api/reports", app.HandleReportsAPI)
	app.Mux.HandleFunc("/api/export", app.HandleExportCSV)
	app.Mux.HandleFunc("/api/currency", app.HandleCurrencyAPI)
	app.Mux.HandleFunc("/api/profile", app.HandleProfileAPI)

	// Net Worth & Wealth APIs
	app.Mux.HandleFunc("/api/net-worth", app.HandleNetWorthAPI)
	app.Mux.HandleFunc("/api/net-worth/items", app.HandleCustomAssetLiabilityAPI)
	app.Mux.HandleFunc("/api/net-worth/items/", app.HandleCustomAssetLiabilityByIDAPI)

	// Receipts & Document OCR Scanner APIs
	app.Mux.HandleFunc("/api/receipts", app.HandleReceiptsAPI)
	app.Mux.HandleFunc("/api/receipts/scan", app.HandleReceiptScanAPI)
	app.Mux.HandleFunc("/api/receipts/parse-text", app.HandleParseReceiptTextAPI)
	app.Mux.HandleFunc("/api/receipts/", app.HandleReceiptByIDAPI)

	// Cash Flow Forecasting & Runway Predictor APIs
	app.Mux.HandleFunc("/api/forecast", app.HandleForecastAPI)
	app.Mux.HandleFunc("/api/forecast/simulate", app.HandleForecastSimulateAPI)
	app.Mux.HandleFunc("/api/forecast/settings", app.HandleForecastSettingsAPI)
	app.Mux.HandleFunc("/api/forecast/incomes", app.HandleForecastIncomesAPI)
	app.Mux.HandleFunc("/api/forecast/incomes/", app.HandleForecastIncomeByIDAPI)

	// AI Settings & Key Test (shared by the Spendly Assistant's provider chain)
	app.Mux.HandleFunc("/api/ai/settings", app.HandleAISettingsAPI)
	app.Mux.HandleFunc("/api/ai/test-key", app.HandleAITestKeyAPI)

	// Spendly Assistant (chat over the user's own data; changes need explicit confirmation)
	app.Mux.HandleFunc("/api/assistant/chat", app.HandleAssistantChat)
	app.Mux.HandleFunc("/api/assistant/confirm", app.HandleAssistantConfirm)
	app.Mux.HandleFunc("/api/assistant/memories", app.HandleAssistantMemories)
	app.Mux.HandleFunc("/api/assistant/memories/", app.HandleAssistantMemoryByID)
	app.Mux.HandleFunc("/api/assistant/settings", app.HandleAssistantSettings)

	// Health check
	app.Mux.HandleFunc("/healthz", app.healthCheck())
}

// renderTemplate executes an embedded template.
func (app *App) renderTemplate(w http.ResponseWriter, name string, data any) {
	// Render into a buffer first: writing straight to the ResponseWriter on
	// a mid-render failure would send a 200 with a corrupt half-rendered page
	// followed by an error string.
	var buf bytes.Buffer
	if err := app.Tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("error rendering template %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

// getSessionUser extracts the username from the session cookie or Bearer header.
// Tokens are never accepted from the URL, where they leak into history and logs.
func (app *App) getSessionUser(r *http.Request) (string, bool) {
	token := ""
	if c, err := r.Cookie("session"); err == nil && c.Value != "" {
		token = c.Value
	} else if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		token = strings.TrimPrefix(auth, "Bearer ")
	}
	if token == "" {
		return "", false
	}
	username, ok := app.DB.ValidateSession(token)
	if ok {
		app.DB.rememberZone(username, r)
	}
	return username, ok
}

// ─── Page Handlers ──────────────────────────────────────────────────────────

func (app *App) HandleHome(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/", "", "/index", "/index.html", "/api", "/api/index", "/api/index/":
		if _, ok := app.getSessionUser(r); ok {
			http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
			return
		}
		app.renderTemplate(w, "index.html", nil)
		return
	default:
		http.NotFound(w, r)
		return
	}
}

func (app *App) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if _, ok := app.getSessionUser(r); ok {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	app.renderTemplate(w, "login.html", nil)
}

func (app *App) HandleSignUp(w http.ResponseWriter, r *http.Request) {
	if _, ok := app.getSessionUser(r); ok {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	app.renderTemplate(w, "sign-up.html", nil)
}

func (app *App) HandleDashboard(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := app.DB.GetCurrency(username)
	_, _, balance, _ := app.DB.CalculateTotals(username)
	// The same figures the page refreshes from HandleAnalytics, so nothing changes
	// under the reader once it has loaded.
	now := app.DB.now(username)
	txs, _ := app.DB.GetTransactions(username)
	income, expenses, savingsRate := monthTotals(withoutTransfers(txs), now)

	prof, _ := app.DB.GetProfile(username)
	fullName := ""
	email := ""
	firstName := username
	if prof != nil {
		fullName = prof.FullName
		email = prof.Email
		if strings.TrimSpace(prof.FullName) != "" {
			parts := strings.Fields(prof.FullName)
			if len(parts) > 0 {
				firstName = parts[0]
			}
		}
	}

	data := struct {
		Username    string
		FirstName   string
		Greeting    string
		Today       string
		FullName    string
		Email       string
		Currency    string
		IncomeFmt   string
		ExpensesFmt string
		BalanceFmt  string
		SavingsRate int
	}{
		Username:    username,
		FirstName:   firstName,
		Greeting:    greetingWord(now),
		Today:       now.Format("2006-01-02"),
		FullName:    fullName,
		Email:       email,
		Currency:    curr,
		IncomeFmt:   formatMoney(income, curr),
		ExpensesFmt: formatMoney(expenses, curr),
		BalanceFmt:  formatMoney(balance, curr),
		SavingsRate: savingsRate,
	}

	app.renderTemplate(w, "dashboard.html", data)
}

// monthTotals adds up money in and out for now's month, and the share kept in percent.
func monthTotals(txs []Transaction, now time.Time) (income, expense float64, savingsRate int) {
	for _, t := range txs {
		if t.Date.Year() != now.Year() || t.Date.Month() != now.Month() {
			continue
		}
		if t.Type == "income" {
			income += t.Amount
		} else {
			expense += t.Amount
		}
	}
	if income > expense {
		savingsRate = int((income - expense) / income * 100)
	}
	return income, expense, savingsRate
}

// greetingWord matches the wording dashboard.html uses.
func greetingWord(now time.Time) string {
	switch h := now.Hour(); {
	case h >= 4 && h < 12:
		return "Good morning"
	case h >= 12 && h < 17:
		return "Good afternoon"
	}
	return "Good evening"
}

func (app *App) HandleTransactionsPage(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := app.DB.GetCurrency(username)
	income, expenses, balance, _ := app.DB.CalculateTotals(username)

	prof, _ := app.DB.GetProfile(username)
	fullName := ""
	email := ""
	firstName := username
	if prof != nil {
		fullName = prof.FullName
		email = prof.Email
		if strings.TrimSpace(prof.FullName) != "" {
			parts := strings.Fields(prof.FullName)
			if len(parts) > 0 {
				firstName = parts[0]
			}
		}
	}

	data := struct {
		Username    string
		FirstName   string
		FullName    string
		Email       string
		Currency    string
		IncomeFmt   string
		ExpensesFmt string
		BalanceFmt  string
	}{
		Username:    username,
		FirstName:   firstName,
		FullName:    fullName,
		Email:       email,
		Currency:    curr,
		IncomeFmt:   formatMoney(income, curr),
		ExpensesFmt: formatMoney(expenses, curr),
		BalanceFmt:  formatMoney(balance, curr),
	}

	app.renderTemplate(w, "transactions.html", data)
}

// ─── Auth API Handlers ─────────────────────────────────────────────────────

func (app *App) HandleSignupAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Rate limiting: prevent automated account spam
	if !app.signupLimiter.Allow(GetClientIP(r)) {
		if strings.Contains(r.Header.Get("Accept"), "application/json") || r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
			jsonError(w, "too many signup attempts, please try again in a few minutes", http.StatusTooManyRequests)
			return
		}
		http.Redirect(w, r, "/sign-up?error=Too+many+attempts.+Please+wait+a+few+minutes.", http.StatusSeeOther)
		return
	}

	r.ParseMultipartForm(1 << 20)
	fullName := strings.TrimSpace(r.FormValue("name"))
	if fullName == "" {
		fullName = strings.TrimSpace(r.FormValue("full_name"))
	}
	username := strings.TrimSpace(r.FormValue("username"))
	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")

	if err := app.DB.Signup(username, email, password, fullName); err != nil {
		if strings.Contains(r.Header.Get("Accept"), "application/json") || r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
			jsonError(w, err.Error(), http.StatusConflict)
			return
		}
		http.Redirect(w, r, "/sign-up?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	token, err := app.DB.Login(username, password)
	if err != nil {
		if strings.Contains(r.Header.Get("Accept"), "application/json") || r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/login?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	app.setSessionCookie(w, r, token)
	if strings.Contains(r.Header.Get("Accept"), "application/json") || r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		jsonOK(w, map[string]string{
			"redirect": "/dashboard",
			"token":    token,
		})
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (app *App) HandleLoginAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Rate limiting: prevent credential brute-forcing
	if !app.loginLimiter.Allow(GetClientIP(r)) {
		if strings.Contains(r.Header.Get("Accept"), "application/json") || r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
			jsonError(w, "too many login attempts, please try again in a minute", http.StatusTooManyRequests)
			return
		}
		http.Redirect(w, r, "/login?error=Too+many+attempts.+Please+wait+a+moment.", http.StatusSeeOther)
		return
	}

	r.ParseMultipartForm(1 << 20)
	identifier := strings.TrimSpace(r.FormValue("identifier"))
	if identifier == "" {
		identifier = strings.TrimSpace(r.FormValue("username"))
	}
	if identifier == "" {
		identifier = strings.TrimSpace(r.FormValue("email"))
	}
	password := r.FormValue("password")

	token, err := app.DB.Login(identifier, password)
	if err != nil {
		if strings.Contains(r.Header.Get("Accept"), "application/json") || r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
			jsonError(w, err.Error(), http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, "/login?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	// Only failures count: many people can share one address (offices, mobile networks).
	app.loginLimiter.Refund(GetClientIP(r))
	app.setSessionCookie(w, r, token)
	if strings.Contains(r.Header.Get("Accept"), "application/json") || r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		jsonOK(w, map[string]string{
			"redirect": "/dashboard",
			"token":    token,
		})
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (app *App) HandleLogoutAPI(w http.ResponseWriter, r *http.Request) {
	// Logout mutates session state, so only POST may trigger it: a GET
	// endpoint would let any page log the user out via a top-level
	// navigation, which SameSite=Lax still sends cookies on.
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	c, err := r.Cookie("session")
	if err == nil {
		app.DB.Logout(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: "session", Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ─── Transaction API Handlers ───────────────────────────────────────────────

func (app *App) HandleTransactions(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		txs, err := app.DB.GetTransactions(username)
		if err != nil {
			jsonError(w, "failed to fetch transactions", http.StatusInternalServerError)
			return
		}
		if txs == nil {
			txs = []Transaction{}
		}
		if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n < len(txs) {
			txs = txs[:n] // newest first
		}
		jsonOK(w, txs)
	case http.MethodPost:
		r.ParseMultipartForm(1 << 20)
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		category := strings.TrimSpace(r.FormValue("category"))
		note := strings.TrimSpace(r.FormValue("note"))
		txnType := strings.TrimSpace(r.FormValue("type"))
		dateStr := strings.TrimSpace(r.FormValue("date"))

		if amountStr == "" || txnType == "" {
			jsonError(w, "amount and type are required", http.StatusBadRequest)
			return
		}
		if category == "" {
			category = "other"
		}
		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "invalid amount", http.StatusBadRequest)
			return
		}
		if txnType != "income" && txnType != "expense" {
			jsonError(w, "type must be income or expense", http.StatusBadRequest)
			return
		}

		txDate := app.DB.now(username)
		if dateStr != "" {
			parsedDate, dateOK := parseFormDate(dateStr, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			txDate = parsedDate
		}

		tags := strings.TrimSpace(r.FormValue("tags"))
		accountID, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("account_id")))
		if err := app.DB.AddTransactionFull(username, amount, category, note, txnType, tags, accountID, txDate); err != nil {
			jsonError(w, "failed to save transaction", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]string{"status": "ok"})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleTransactionByID(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	parts := strings.Split(r.URL.Path, "/")
	id, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		jsonError(w, "invalid id", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodPut:
		r.ParseMultipartForm(1 << 20)
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		category := strings.TrimSpace(r.FormValue("category"))
		note := strings.TrimSpace(r.FormValue("note"))
		txnType := strings.TrimSpace(r.FormValue("type"))
		dateStr := strings.TrimSpace(r.FormValue("date"))

		if amountStr == "" || txnType == "" {
			jsonError(w, "amount and type are required", http.StatusBadRequest)
			return
		}
		if category == "" {
			category = "other"
		}
		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "invalid amount", http.StatusBadRequest)
			return
		}
		if txnType != "income" && txnType != "expense" {
			jsonError(w, "type must be income or expense", http.StatusBadRequest)
			return
		}

		var optDate []time.Time
		if dateStr != "" {
			parsed, ok := parseFormDate(dateStr, app.DB.now(username))
			if !ok {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			optDate = append(optDate, parsed)
		}

		tags := strings.TrimSpace(r.FormValue("tags"))
		accountID, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("account_id")))
		updated, err := app.DB.UpdateTransactionFull(id, username, amount, category, note, txnType, tags, accountID, optDate...)
		if err != nil || !updated {
			jsonError(w, "transaction not found or update failed", http.StatusNotFound)
			return
		}
		jsonOK(w, map[string]string{"status": "updated"})
	case http.MethodDelete:
		deleted, err := app.DB.DeleteTransaction(id, username)
		if err != nil || !deleted {
			jsonError(w, "transaction not found", http.StatusNotFound)
			return
		}
		jsonOK(w, map[string]string{"status": "deleted"})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ─── Budgets API Handlers ───────────────────────────────────────────────────

func (app *App) HandleBudgets(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		budgets, _ := app.DB.GetBudgets(username)
		spending, _ := app.DB.GetCurrentMonthSpending(username)
		smartRep, _ := app.DB.GetSmartBudgetReport(username)
		jsonOK(w, map[string]any{
			"budgets":      budgets,
			"spending":     spending,
			"currency":     app.DB.GetCurrency(username),
			"smart_report": smartRep,
		})
	case http.MethodPost:
		r.ParseMultipartForm(1 << 20)
		category := strings.TrimSpace(r.FormValue("category"))
		limitStr := strings.TrimSpace(r.FormValue("limit"))
		if category == "" {
			jsonError(w, "category is required", http.StatusBadRequest)
			return
		}
		limit, err := parseMoney(limitStr)
		if err != nil {
			jsonError(w, "invalid limit", http.StatusBadRequest)
			return
		}
		if err := app.DB.SetBudget(username, category, limit); err != nil {
			jsonError(w, "failed to set budget", http.StatusInternalServerError)
			return
		}
		budgets, _ := app.DB.GetBudgets(username)
		spending, _ := app.DB.GetCurrentMonthSpending(username)
		smartRep, _ := app.DB.GetSmartBudgetReport(username)
		jsonOK(w, map[string]any{
			"status":       "ok",
			"budgets":      budgets,
			"spending":     spending,
			"smart_report": smartRep,
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleSmartBudgetsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	report, err := app.DB.GetSmartBudgetReport(username)
	if err != nil {
		log.Printf("compute smart budget report failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	jsonOK(w, report)
}

func (app *App) HandleAuto503020API(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.ParseMultipartForm(1 << 20)
	var baseIncome float64
	incomeStr := strings.TrimSpace(r.FormValue("base_income"))
	if incomeStr != "" {
		baseIncome, _ = parseMoney(incomeStr)
	}

	budgets, err := app.DB.Apply503020AutoBudget(username, baseIncome)
	if err != nil {
		if errors.Is(err, errIncomeNeeded) {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		log.Printf("apply auto 50/30/20 budget failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	report, _ := app.DB.GetSmartBudgetReport(username)
	jsonOK(w, map[string]any{
		"status":  "ok",
		"message": "50/30/20 budget allocations successfully configured!",
		"budgets": budgets,
		"report":  report,
	})
}

// ─── Analytics API Handlers ─────────────────────────────────────────────────

func (app *App) HandleAnalytics(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	txs, _ := app.DB.GetTransactions(username)
	txs = withoutTransfers(txs)
	now := app.DB.now(username)
	thisMonthIncome, thisMonthExpense, savingsRate := monthTotals(txs, now)

	timeframe := strings.TrimSpace(r.URL.Query().Get("timeframe"))
	if timeframe == "" {
		if m := strings.TrimSpace(r.URL.Query().Get("months")); m != "" {
			timeframe = m + "m"
		} else {
			timeframe = "6m"
		}
	}
	start := strings.TrimSpace(r.URL.Query().Get("start"))
	end := strings.TrimSpace(r.URL.Query().Get("end"))

	income, expense, balance, _ := app.DB.CalculateTotals(username)
	breakdown, _ := app.DB.CategoryBreakdown(username, false)
	trends, _ := app.DB.GetTrendsByTimeFrame(username, timeframe, start, end)

	var trendIncome, trendExpense float64
	for _, tr := range trends {
		trendIncome += tr.Income
		trendExpense += tr.Expense
	}

	// Mobile monthly overview calculations
	thisMonthSavings := thisMonthIncome - thisMonthExpense
	day := now.Day()
	if day < 1 {
		day = 1
	}
	dailyAvg := thisMonthExpense / float64(day)

	// Previous month calculations for Month-over-Month deltas
	// From the 1st: a month before the 31st can land back in this month.
	prevMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -1, 0)
	var prevMonthIncome, prevMonthExpense float64
	for _, t := range txs {
		if t.Date.Year() == prevMonth.Year() && t.Date.Month() == prevMonth.Month() {
			if t.Type == "income" {
				prevMonthIncome += t.Amount
			} else {
				prevMonthExpense += t.Amount
			}
		}
	}
	prevMonthSavings := prevMonthIncome - prevMonthExpense
	daysInPrevMonth := time.Date(prevMonth.Year(), prevMonth.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	prevDailyAvg := 0.0
	if daysInPrevMonth > 0 {
		prevDailyAvg = prevMonthExpense / float64(daysInPrevMonth)
	}

	savingsMomPct := 0.0
	savingsMomDir := "up"
	if prevMonthSavings != 0 {
		diff := ((thisMonthSavings - prevMonthSavings) / math.Abs(prevMonthSavings)) * 100
		if diff >= 0 {
			savingsMomDir = "up"
			savingsMomPct = diff
		} else {
			savingsMomDir = "down"
			savingsMomPct = math.Abs(diff)
		}
	} else if thisMonthSavings > 0 {
		savingsMomDir = "up"
		savingsMomPct = 100
	}

	dailyAvgMomPct := 0.0
	dailyAvgMomDir := "down"
	if prevDailyAvg != 0 {
		diff := ((dailyAvg - prevDailyAvg) / prevDailyAvg) * 100
		if diff >= 0 {
			dailyAvgMomDir = "up"
			dailyAvgMomPct = diff
		} else {
			dailyAvgMomDir = "down"
			dailyAvgMomPct = math.Abs(diff)
		}
	}

	budgets, _ := app.DB.GetBudgets(username)
	var totalBudgetLimit float64
	for _, limit := range budgets {
		totalBudgetLimit += limit
	}
	budgetUsedPct := 0
	if totalBudgetLimit > 0 {
		budgetUsedPct = int((thisMonthExpense / totalBudgetLimit) * 100)
		if budgetUsedPct > 100 {
			budgetUsedPct = 100
		}
	}

	jsonOK(w, map[string]any{
		"category_breakdown": breakdown,
		"trends":             trends,
		"timeframe":          timeframe,
		"trend_summary": map[string]any{
			"income":  trendIncome,
			"expense": trendExpense,
			"net":     trendIncome - trendExpense,
		},
		"summary": map[string]any{
			"total_income":       income,
			"total_expense":      expense,
			"balance":            balance,
			"this_month_income":  thisMonthIncome,
			"this_month_expense": thisMonthExpense,
			"this_month_savings": thisMonthSavings,
			"daily_average":      dailyAvg,
			"savings_mom_pct":    savingsMomPct,
			"savings_mom_dir":    savingsMomDir,
			"daily_avg_mom_pct":  dailyAvgMomPct,
			"daily_avg_mom_dir":  dailyAvgMomDir,
			"prev_month_name":    prevMonth.Format("Jan"),
			"budget_used_pct":    budgetUsedPct,
			"savings_rate":       savingsRate,
			"currency":           app.DB.GetCurrency(username),
		},
	})
}

// ─── Financial Reports & Analytics Handlers ─────────────────────────────────

func (app *App) HandleReportsPage(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := app.DB.GetCurrency(username)
	prof, _ := app.DB.GetProfile(username)
	fullName := ""
	email := ""
	if prof != nil {
		fullName = prof.FullName
		email = prof.Email
	}

	data := struct {
		Username string
		FullName string
		Email    string
		Currency string
	}{
		Username: username,
		FullName: fullName,
		Email:    email,
		Currency: curr,
	}

	app.renderTemplate(w, "reports.html", data)
}

func (app *App) HandleReportsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	timeframe := r.URL.Query().Get("timeframe")
	startDateStr := r.URL.Query().Get("start")
	endDateStr := r.URL.Query().Get("end")
	accIDStr := r.URL.Query().Get("account_id")
	categoryFilter := r.URL.Query().Get("category")

	accID := 0
	if accIDStr != "" && accIDStr != "all" {
		accID, _ = strconv.Atoi(accIDStr)
	}

	report, err := app.DB.GetDetailedFinancialReport(username, timeframe, startDateStr, endDateStr, accID, categoryFilter)
	if err != nil {
		log.Printf("request failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	jsonOK(w, report)
}

// ─── CSV & JSON Export API Handler ──────────────────────────────────────────

// parseFormDate parses a client-supplied YYYY-MM-DD value, merging in the
// current time of day. ok is false only when the value is non-empty but
// unparseable — the caller must reject the request rather than silently
// saving the record with today's date while the client believes its date
// was stored.
func parseFormDate(s string, now time.Time) (time.Time, bool) {
	if strings.TrimSpace(s) == "" {
		return time.Time{}, true
	}
	parsed, err := time.Parse("2006-01-02", strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, false
	}
	return time.Date(parsed.Year(), parsed.Month(), parsed.Day(), now.Hour(), now.Minute(), now.Second(), 0, time.Local), true
}

// csvSafeCell neutralizes spreadsheet formula injection: a CSV cell starting
// with =, +, -, @ or tab executes as a formula when the export is opened in
// Excel or Sheets (e.g. =HYPERLINK(...) exfiltrates data, =cmd|... runs
// commands). A leading apostrophe forces text mode. Only user-controlled
// text fields are passed through this; server-formatted numerics and dates
// are unaffected.
func csvSafeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// exportFilenameBase returns a header-safe filename fragment for the user:
// signup now restricts usernames to [a-zA-Z0-9_.-], but accounts created
// before that rule may contain quotes, spaces or CRLF that would corrupt the
// Content-Disposition header.
func exportFilenameBase(username string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '_'
	}, username)
}

func (app *App) HandleExportCSV(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	timeframe := r.URL.Query().Get("timeframe")
	startDateStr := r.URL.Query().Get("start")
	endDateStr := r.URL.Query().Get("end")
	accIDStr := r.URL.Query().Get("account_id")
	categoryFilter := r.URL.Query().Get("category")
	typeFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))

	accID := 0
	if accIDStr != "" && accIDStr != "all" {
		accID, _ = strconv.Atoi(accIDStr)
	}

	report, err := app.DB.GetDetailedFinancialReport(username, timeframe, startDateStr, endDateStr, accID, categoryFilter)
	if err != nil {
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}

	txs := report.Transactions
	if typeFilter != "" && typeFilter != "all" {
		var matched []Transaction
		for _, t := range txs {
			if strings.ToLower(t.Type) == typeFilter {
				matched = append(matched, t)
			}
		}
		txs = matched
	}

	if format == "json" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"spendly_%s_export.json\"", exportFilenameBase(username)))
		_ = json.NewEncoder(w).Encode(txs)
		return
	}

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"spendly_%s_transactions.csv\"", exportFilenameBase(username)))

	writer := csv.NewWriter(w)
	defer writer.Flush()

	writer.Write([]string{"ID", "Date", "Type", "Category", "Wallet", "Amount", "Tags", "Note"})
	for _, t := range txs {
		accName := t.AccountName
		if accName == "" {
			accName = "Main Wallet"
		}
		// Labelled so that summing the income or expense rows matches the app.
		txnType := t.Type
		if t.IsTransfer {
			txnType += " (transfer)"
		}
		writer.Write([]string{
			strconv.Itoa(t.ID),
			t.Date.Format("2006-01-02 15:04:05"),
			txnType,
			csvSafeCell(t.Category),
			csvSafeCell(accName),
			fmt.Sprintf("%.2f", t.Amount),
			csvSafeCell(t.Tags),
			csvSafeCell(t.Note),
		})
	}
}

// ─── Currency API Handler ───────────────────────────────────────────────────

func (app *App) HandleCurrencyAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var curr string
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Currency string `json:"currency"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		curr = strings.TrimSpace(body.Currency)
	} else {
		_ = r.ParseMultipartForm(1 << 20)
		curr = strings.TrimSpace(r.FormValue("currency"))
	}
	if !validCurrency(curr) {
		jsonError(w, errUnknownCurrency.Error(), http.StatusBadRequest)
		return
	}
	if err := app.DB.SetCurrency(username, curr); err != nil {
		log.Printf("set currency failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	jsonOK(w, map[string]string{"currency": curr})
}

// ─── Helpers ───────────────────────────────────────────────────────────────

// maxMoneyAmount caps user-supplied amounts so sums can never overflow to ±Inf,
// which encoding/json refuses to encode.
const maxMoneyAmount = 1e12

var errInvalidMoney = errors.New("amount must be a finite number within range")

// parseMoney is strconv.ParseFloat restricted to finite values of sane magnitude.
func parseMoney(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	if !validMoney(v) {
		return 0, errInvalidMoney
	}
	return v, nil
}

func validMoney(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) <= maxMoneyAmount
}

func formatMoney(v float64, symbol string) string {
	if symbol == "" {
		symbol = "₦"
	}
	isNeg := v < 0
	absV := math.Abs(v)
	intPart := int64(absV)
	cents := int(math.Round((absV - float64(intPart)) * 100))
	if cents == 100 {
		intPart++
		cents = 0
	}
	var s string
	if cents > 0 {
		s = fmt.Sprintf("%s%s.%02d", symbol, comma(intPart), cents)
	} else {
		s = fmt.Sprintf("%s%s", symbol, comma(intPart))
	}
	if isNeg {
		return "-" + s
	}
	return s
}

func formatAmount(v float64) string {
	isNeg := v < 0
	absV := math.Abs(v)
	intPart := int64(absV)
	cents := int(math.Round((absV - float64(intPart)) * 100))
	if cents == 100 {
		intPart++
		cents = 0
	}
	var s string
	if cents > 0 {
		s = fmt.Sprintf("%s.%02d", comma(intPart), cents)
	} else {
		s = comma(intPart)
	}
	if isNeg {
		return "-" + s
	}
	return s
}

func comma(n int64) string {
	isNeg := n < 0
	if isNeg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		if isNeg {
			return "-" + s
		}
		return s
	}
	var parts []string
	for i := len(s); i > 0; i -= 3 {
		start := i - 3
		if start < 0 {
			start = 0
		}
		parts = append([]string{s[start:i]}, parts...)
	}
	res := strings.Join(parts, ",")
	if isNeg {
		res = "-" + res
	}
	return res
}

func jsonOK(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

// jsonCreated is jsonOK with status 201. Headers set after the status are ignored,
// so the type has to come first.
func jsonCreated(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(data)
}

func jsonError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// ─── Profile API Handler ───────────────────────────────────────────────────

func (app *App) HandleProfileAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		prof, err := app.DB.GetProfile(username)
		if err != nil {
			jsonError(w, "failed to get profile", http.StatusInternalServerError)
			return
		}
		jsonOK(w, prof)

	case http.MethodPost, http.MethodPut:
		_ = r.ParseMultipartForm(1 << 20)
		fullName := strings.TrimSpace(r.FormValue("full_name"))
		email := strings.TrimSpace(r.FormValue("email"))
		currency := strings.TrimSpace(r.FormValue("currency"))
		currentPass := r.FormValue("current_password")
		newPass := r.FormValue("new_password")

		if err := app.DB.UpdateProfile(username, fullName, email, currency, currentPass, newPass); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if newPass != "" {
			// UpdateProfile revoked every session; keep this browser signed in.
			if token, err := app.DB.Login(username, newPass); err == nil {
				app.setSessionCookie(w, r, token)
			}
		}

		prof, _ := app.DB.GetProfile(username)
		jsonOK(w, map[string]any{
			"status": "ok",
			"user":   prof,
		})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ─── Debts & IOUs Handlers ──────────────────────────────────────────────────

func (app *App) HandleDebts(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := app.DB.GetCurrency(username)
	prof, _ := app.DB.GetProfile(username)
	fullName := ""
	email := ""
	if prof != nil {
		fullName = prof.FullName
		email = prof.Email
	}

	data := struct {
		Username string
		FullName string
		Email    string
		Currency string
	}{
		Username: username,
		FullName: fullName,
		Email:    email,
		Currency: curr,
	}

	app.renderTemplate(w, "debts.html", data)
}

func (app *App) HandleDebtsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		debts, summary, err := app.DB.GetDebts(username)
		if err != nil {
			jsonError(w, "failed to get debts", http.StatusInternalServerError)
			return
		}
		if debts == nil {
			debts = []Debt{}
		}
		jsonOK(w, map[string]any{
			"debts":   debts,
			"summary": summary,
		})

	case http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		personName := strings.TrimSpace(r.FormValue("person_name"))
		debtType := strings.TrimSpace(r.FormValue("type"))
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		dueDateStr := strings.TrimSpace(r.FormValue("due_date"))
		note := strings.TrimSpace(r.FormValue("note"))

		if personName == "" || amountStr == "" {
			jsonError(w, "person name and amount are required", http.StatusBadRequest)
			return
		}

		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "invalid amount", http.StatusBadRequest)
			return
		}

		var dueDate *time.Time
		if dueDateStr != "" {
			parsedDate, dateOK := parseFormDate(dueDateStr, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			dueDate = &parsedDate
		}

		debt, err := app.DB.CreateDebt(username, personName, debtType, amount, dueDate, note)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		jsonCreated(w, debt)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleDebtByID(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/debts/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}

	id, err := strconv.Atoi(parts[0])
	if err != nil || id <= 0 {
		jsonError(w, "invalid debt id", http.StatusBadRequest)
		return
	}

	// Check if this is /api/debts/{id}/pay
	if len(parts) == 2 && parts[1] == "pay" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		_ = r.ParseMultipartForm(1 << 20)
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		paymentDateStr := strings.TrimSpace(r.FormValue("date"))
		logTxnStr := strings.TrimSpace(r.FormValue("log_transaction"))

		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "invalid payment amount", http.StatusBadRequest)
			return
		}

		paymentDate := app.DB.now(username)
		if paymentDateStr != "" {
			parsedDate, dateOK := parseFormDate(paymentDateStr, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			paymentDate = parsedDate
		}

		logTxn := true
		if logTxnStr == "false" || logTxnStr == "0" {
			logTxn = false
		}

		debt, err := app.DB.RecordDebtPayment(id, username, amount, paymentDate, logTxn)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		jsonOK(w, map[string]any{
			"status": "payment_recorded",
			"debt":   debt,
		})
		return
	}

	switch r.Method {
	case http.MethodGet:
		debt, err := app.DB.GetDebtByID(id, username)
		if err != nil {
			jsonError(w, "debt not found", http.StatusNotFound)
			return
		}
		jsonOK(w, debt)

	case http.MethodPut, http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		personName := strings.TrimSpace(r.FormValue("person_name"))
		debtType := strings.TrimSpace(r.FormValue("type"))
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		dueDateStr := strings.TrimSpace(r.FormValue("due_date"))
		note := strings.TrimSpace(r.FormValue("note"))

		if personName == "" || amountStr == "" {
			jsonError(w, "person name and amount are required", http.StatusBadRequest)
			return
		}

		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "invalid amount", http.StatusBadRequest)
			return
		}

		var dueDate *time.Time
		if dueDateStr != "" {
			parsedDate, dateOK := parseFormDate(dueDateStr, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			dueDate = &parsedDate
		}

		if err := app.DB.UpdateDebt(id, username, personName, debtType, amount, dueDate, note); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		debt, _ := app.DB.GetDebtByID(id, username)
		jsonOK(w, debt)

	case http.MethodDelete:
		deleted, err := app.DB.DeleteDebt(id, username)
		if err != nil || !deleted {
			jsonError(w, "debt not found or delete failed", http.StatusNotFound)
			return
		}
		jsonOK(w, map[string]string{"status": "deleted"})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ─── Subscriptions & Recurring Bills Handlers ───────────────────────────────

func (app *App) HandleSubscriptionsPage(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := app.DB.GetCurrency(username)
	prof, _ := app.DB.GetProfile(username)
	fullName := ""
	email := ""
	if prof != nil {
		fullName = prof.FullName
		email = prof.Email
	}

	data := struct {
		Username string
		FullName string
		Email    string
		Currency string
	}{
		Username: username,
		FullName: fullName,
		Email:    email,
		Currency: curr,
	}

	app.renderTemplate(w, "subscriptions.html", data)
}

func (app *App) HandleSubscriptionsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	curr := app.DB.GetCurrency(username)

	switch r.Method {
	case http.MethodGet:
		subs, err := app.DB.GetSubscriptions(username)
		if err != nil {
			jsonError(w, "failed to get subscriptions", http.StatusInternalServerError)
			return
		}
		for i := range subs {
			subs[i].AmountFmt = formatMoney(subs[i].Amount, curr)
		}
		commitment, _ := app.DB.GetMonthlyCommitment(username)

		jsonOK(w, map[string]any{
			"subscriptions":          subs,
			"monthly_commitment":     commitment,
			"monthly_commitment_fmt": formatMoney(commitment, curr),
			"count":                  len(subs),
			"currency":               curr,
		})

	case http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		name := strings.TrimSpace(r.FormValue("name"))
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		category := strings.TrimSpace(r.FormValue("category"))
		billingCycle := strings.TrimSpace(r.FormValue("billing_cycle"))
		nextDueDateStr := strings.TrimSpace(r.FormValue("next_due_date"))

		if name == "" || amountStr == "" {
			jsonError(w, "subscription name and amount are required", http.StatusBadRequest)
			return
		}

		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "invalid amount", http.StatusBadRequest)
			return
		}

		nextDueDate := app.DB.now(username)
		if nextDueDateStr != "" {
			parsedDate, dateOK := parseFormDate(nextDueDateStr, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			nextDueDate = parsedDate
		}

		sub, err := app.DB.AddSubscription(username, name, amount, category, billingCycle, nextDueDate)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		sub.AmountFmt = formatMoney(sub.Amount, curr)

		jsonCreated(w, sub)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleSubscriptionByID(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/subscriptions/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}

	id, err := strconv.Atoi(parts[0])
	if err != nil || id <= 0 {
		jsonError(w, "invalid subscription id", http.StatusBadRequest)
		return
	}

	curr := app.DB.GetCurrency(username)

	// Check for /api/subscriptions/{id}/pay
	if len(parts) == 2 && parts[1] == "pay" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		sub, err := app.DB.PaySubscription(id, username)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		sub.AmountFmt = formatMoney(sub.Amount, curr)

		_, _, balance, _ := app.DB.CalculateTotals(username)
		commitment, _ := app.DB.GetMonthlyCommitment(username)

		jsonOK(w, map[string]any{
			"status":                 "paid",
			"subscription":           sub,
			"balance":                balance,
			"balance_fmt":            formatMoney(balance, curr),
			"monthly_commitment":     commitment,
			"monthly_commitment_fmt": formatMoney(commitment, curr),
		})
		return
	}

	switch r.Method {
	case http.MethodPut, http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		name := strings.TrimSpace(r.FormValue("name"))
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		category := strings.TrimSpace(r.FormValue("category"))
		billingCycle := strings.TrimSpace(r.FormValue("billing_cycle"))
		nextDueDateStr := strings.TrimSpace(r.FormValue("next_due_date"))
		status := strings.TrimSpace(r.FormValue("status"))

		if name == "" || amountStr == "" {
			jsonError(w, "subscription name and amount are required", http.StatusBadRequest)
			return
		}

		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "invalid amount", http.StatusBadRequest)
			return
		}

		nextDueDate := app.DB.now(username)
		if nextDueDateStr != "" {
			parsedDate, dateOK := parseFormDate(nextDueDateStr, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			nextDueDate = parsedDate
		}

		sub, err := app.DB.UpdateSubscription(id, username, name, amount, category, billingCycle, nextDueDate, status)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		sub.AmountFmt = formatMoney(sub.Amount, curr)
		jsonOK(w, sub)

	case http.MethodDelete:
		deleted, err := app.DB.DeleteSubscription(id, username)
		if err != nil || !deleted {
			jsonError(w, "subscription not found or delete failed", http.StatusNotFound)
			return
		}
		jsonOK(w, map[string]string{"status": "deleted"})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ─── Savings Goals & Virtual Pots Handlers ──────────────────────────────────

func (app *App) HandleGoalsPage(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := app.DB.GetCurrency(username)
	prof, _ := app.DB.GetProfile(username)
	fullName := ""
	email := ""
	if prof != nil {
		fullName = prof.FullName
		email = prof.Email
	}

	data := struct {
		Username string
		FullName string
		Email    string
		Currency string
	}{
		Username: username,
		FullName: fullName,
		Email:    email,
		Currency: curr,
	}

	app.renderTemplate(w, "goals.html", data)
}

func (app *App) HandleGoalsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	curr := app.DB.GetCurrency(username)

	switch r.Method {
	case http.MethodGet:
		goals, summary, err := app.DB.GetGoals(username)
		if err != nil {
			jsonError(w, "failed to get savings goals", http.StatusInternalServerError)
			return
		}
		for i := range goals {
			goals[i].TargetFmt = formatMoney(goals[i].TargetAmount, curr)
			goals[i].SavedFmt = formatMoney(goals[i].SavedAmount, curr)
			goals[i].RemainingFmt = formatMoney(goals[i].Remaining, curr)
		}
		summary.TotalSavedFmt = formatMoney(summary.TotalSaved, curr)
		summary.TotalTargetFmt = formatMoney(summary.TotalTarget, curr)
		summary.TotalRemainFmt = formatMoney(summary.TotalRemaining, curr)

		jsonOK(w, map[string]any{
			"goals":    goals,
			"summary":  summary,
			"currency": curr,
		})

	case http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		name := strings.TrimSpace(r.FormValue("name"))
		targetAmountStr := strings.TrimSpace(r.FormValue("target_amount"))
		targetDateStr := strings.TrimSpace(r.FormValue("target_date"))
		emoji := strings.TrimSpace(r.FormValue("emoji"))
		color := strings.TrimSpace(r.FormValue("color"))
		category := strings.TrimSpace(r.FormValue("category"))

		if name == "" || targetAmountStr == "" {
			jsonError(w, "goal name and target amount are required", http.StatusBadRequest)
			return
		}

		targetAmount, err := parseMoney(targetAmountStr)
		if err != nil || targetAmount <= 0 {
			jsonError(w, "target amount must be greater than zero", http.StatusBadRequest)
			return
		}

		var targetDate *time.Time
		if targetDateStr != "" {
			parsedDate, dateOK := parseFormDate(targetDateStr, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			targetDate = &parsedDate
		}

		goal, err := app.DB.CreateGoal(username, name, targetAmount, targetDate, emoji, color, category)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		goal.TargetFmt = formatMoney(goal.TargetAmount, curr)
		goal.SavedFmt = formatMoney(goal.SavedAmount, curr)
		goal.RemainingFmt = formatMoney(goal.Remaining, curr)

		jsonCreated(w, goal)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleGoalByID(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/goals/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}

	id, err := strconv.Atoi(parts[0])
	if err != nil || id <= 0 {
		jsonError(w, "invalid goal id", http.StatusBadRequest)
		return
	}

	curr := app.DB.GetCurrency(username)

	// Sub-route: /api/goals/{id}/deposit
	if len(parts) == 2 && parts[1] == "deposit" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		_ = r.ParseMultipartForm(1 << 20)
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		note := strings.TrimSpace(r.FormValue("note"))
		logTx := r.FormValue("log_transaction") == "true" || r.FormValue("log_transaction") == "1"

		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "deposit amount must be greater than zero", http.StatusBadRequest)
			return
		}

		goal, err := app.DB.DepositToGoal(id, username, amount, note, logTx)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		goal.TargetFmt = formatMoney(goal.TargetAmount, curr)
		goal.SavedFmt = formatMoney(goal.SavedAmount, curr)
		goal.RemainingFmt = formatMoney(goal.Remaining, curr)

		_, _, balance, _ := app.DB.CalculateTotals(username)

		jsonOK(w, map[string]any{
			"status":      "deposited",
			"goal":        goal,
			"balance":     balance,
			"balance_fmt": formatMoney(balance, curr),
		})
		return
	}

	// Sub-route: /api/goals/{id}/withdraw
	if len(parts) == 2 && parts[1] == "withdraw" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		_ = r.ParseMultipartForm(1 << 20)
		amountStr := strings.TrimSpace(r.FormValue("amount"))
		note := strings.TrimSpace(r.FormValue("note"))
		logTx := r.FormValue("log_transaction") == "true" || r.FormValue("log_transaction") == "1"

		amount, err := parseMoney(amountStr)
		if err != nil || amount <= 0 {
			jsonError(w, "withdrawal amount must be greater than zero", http.StatusBadRequest)
			return
		}

		goal, err := app.DB.WithdrawFromGoal(id, username, amount, note, logTx)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		goal.TargetFmt = formatMoney(goal.TargetAmount, curr)
		goal.SavedFmt = formatMoney(goal.SavedAmount, curr)
		goal.RemainingFmt = formatMoney(goal.Remaining, curr)

		_, _, balance, _ := app.DB.CalculateTotals(username)

		jsonOK(w, map[string]any{
			"status":      "withdrawn",
			"goal":        goal,
			"balance":     balance,
			"balance_fmt": formatMoney(balance, curr),
		})
		return
	}

	// Root goal item: /api/goals/{id}
	switch r.Method {
	case http.MethodGet:
		goal, contributions, err := app.DB.GetGoalByID(id, username)
		if err != nil {
			jsonError(w, "goal not found", http.StatusNotFound)
			return
		}
		goal.TargetFmt = formatMoney(goal.TargetAmount, curr)
		goal.SavedFmt = formatMoney(goal.SavedAmount, curr)
		goal.RemainingFmt = formatMoney(goal.Remaining, curr)
		for i := range contributions {
			contributions[i].AmountFmt = formatMoney(contributions[i].Amount, curr)
		}

		jsonOK(w, map[string]any{
			"goal":          goal,
			"contributions": contributions,
			"currency":      curr,
		})

	case http.MethodPut, http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		name := strings.TrimSpace(r.FormValue("name"))
		targetAmountStr := strings.TrimSpace(r.FormValue("target_amount"))
		targetDateStr := strings.TrimSpace(r.FormValue("target_date"))
		emoji := strings.TrimSpace(r.FormValue("emoji"))
		color := strings.TrimSpace(r.FormValue("color"))
		category := strings.TrimSpace(r.FormValue("category"))
		status := strings.TrimSpace(r.FormValue("status"))

		if name == "" || targetAmountStr == "" {
			jsonError(w, "goal name and target amount are required", http.StatusBadRequest)
			return
		}

		targetAmount, err := parseMoney(targetAmountStr)
		if err != nil || targetAmount <= 0 {
			jsonError(w, "target amount must be greater than zero", http.StatusBadRequest)
			return
		}

		var targetDate *time.Time
		if targetDateStr != "" {
			parsedDate, dateOK := parseFormDate(targetDateStr, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			targetDate = &parsedDate
		}

		goal, err := app.DB.UpdateGoal(id, username, name, targetAmount, targetDate, emoji, color, category, status)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		goal.TargetFmt = formatMoney(goal.TargetAmount, curr)
		goal.SavedFmt = formatMoney(goal.SavedAmount, curr)
		goal.RemainingFmt = formatMoney(goal.Remaining, curr)
		jsonOK(w, goal)

	case http.MethodDelete:
		returned, deleted, err := app.DB.DeleteGoal(id, username)
		if err != nil {
			log.Printf("delete goal failed: %v", err)
			jsonError(w, "failed to delete goal", http.StatusInternalServerError)
			return
		}
		if !deleted {
			jsonError(w, "goal not found", http.StatusNotFound)
			return
		}
		jsonOK(w, map[string]any{"status": "deleted", "returned": returned, "returned_fmt": formatMoney(returned, curr)})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ─── Custom Categories & Tags Handlers ──────────────────────────────────────

func (app *App) HandleCategoriesAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		cats, err := app.DB.GetCategories(username)
		if err != nil {
			jsonError(w, "failed to fetch categories", http.StatusInternalServerError)
			return
		}
		jsonOK(w, cats)

	case http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			name = strings.TrimSpace(r.FormValue("label"))
		}
		catType := strings.TrimSpace(r.FormValue("type"))
		emoji := strings.TrimSpace(r.FormValue("emoji"))
		if emoji == "" {
			emoji = strings.TrimSpace(r.FormValue("icon"))
		}
		color := strings.TrimSpace(r.FormValue("color"))

		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			var body struct {
				Name  string `json:"name"`
				Label string `json:"label"`
				Type  string `json:"type"`
				Emoji string `json:"emoji"`
				Icon  string `json:"icon"`
				Color string `json:"color"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				if body.Name != "" {
					name = body.Name
				} else if body.Label != "" {
					name = body.Label
				}
				if body.Type != "" {
					catType = body.Type
				}
				if body.Emoji != "" {
					emoji = body.Emoji
				} else if body.Icon != "" {
					emoji = body.Icon
				}
				if body.Color != "" {
					color = body.Color
				}
			}
		}

		if name == "" {
			jsonError(w, "category name is required", http.StatusBadRequest)
			return
		}

		cat, err := app.DB.CreateCategory(username, name, catType, emoji, color)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		jsonCreated(w, cat)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleCategoryByID(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/categories/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}

	id, err := strconv.Atoi(parts[0])
	if err != nil || id <= 0 {
		jsonError(w, "invalid category id", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodPut, http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			name = strings.TrimSpace(r.FormValue("label"))
		}
		emoji := strings.TrimSpace(r.FormValue("emoji"))
		if emoji == "" {
			emoji = strings.TrimSpace(r.FormValue("icon"))
		}
		color := strings.TrimSpace(r.FormValue("color"))

		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			var body struct {
				Name  string `json:"name"`
				Label string `json:"label"`
				Emoji string `json:"emoji"`
				Icon  string `json:"icon"`
				Color string `json:"color"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				if body.Name != "" {
					name = body.Name
				} else if body.Label != "" {
					name = body.Label
				}
				if body.Emoji != "" {
					emoji = body.Emoji
				} else if body.Icon != "" {
					emoji = body.Icon
				}
				if body.Color != "" {
					color = body.Color
				}
			}
		}

		if name == "" {
			jsonError(w, "category name is required", http.StatusBadRequest)
			return
		}

		cat, err := app.DB.UpdateCategory(id, username, name, emoji, color)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonOK(w, cat)

	case http.MethodDelete:
		_ = r.ParseMultipartForm(1 << 20)
		reassignTo := strings.TrimSpace(r.FormValue("reassign_to"))
		if reassignTo == "" {
			reassignTo = strings.TrimSpace(r.URL.Query().Get("reassign_to"))
		}

		deleted, err := app.DB.DeleteCategory(id, username, reassignTo)
		if err != nil || !deleted {
			jsonError(w, "category not found or cannot be deleted", http.StatusNotFound)
			return
		}
		jsonOK(w, map[string]string{"status": "deleted"})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleTagsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	tags, err := app.DB.GetPopularTags(username)
	if err != nil {
		jsonError(w, "failed to fetch tags", http.StatusInternalServerError)
		return
	}
	jsonOK(w, map[string]any{"tags": tags})
}

// ─── Multi-Account & Wallet Handlers ─────────────────────────────────────────

func (app *App) HandleAccountsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		accounts, err := app.DB.GetAccounts(username)
		if err != nil {
			jsonError(w, "failed to fetch accounts", http.StatusInternalServerError)
			return
		}
		curr := app.DB.GetCurrency(username)
		totalBalance := 0.0
		for _, a := range accounts {
			// Money owed on a credit card is already a negative balance.
			totalBalance += a.CurrentBalance
		}
		jsonOK(w, map[string]any{
			"accounts":      accounts,
			"total_balance": totalBalance,
			"total_fmt":     formatMoney(totalBalance, curr),
			"currency":      curr,
		})

	case http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		name := strings.TrimSpace(r.FormValue("name"))
		accType := strings.TrimSpace(r.FormValue("type"))
		currency := strings.TrimSpace(r.FormValue("currency"))
		initBalStr := strings.TrimSpace(r.FormValue("initial_balance"))
		color := strings.TrimSpace(r.FormValue("color"))
		icon := strings.TrimSpace(r.FormValue("icon"))
		if icon == "" {
			icon = strings.TrimSpace(r.FormValue("emoji"))
		}
		isDefaultStr := strings.TrimSpace(r.FormValue("is_default"))
		isDefault := isDefaultStr == "1" || strings.ToLower(isDefaultStr) == "true"

		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			var body struct {
				Name           string  `json:"name"`
				Type           string  `json:"type"`
				Currency       string  `json:"currency"`
				InitialBalance float64 `json:"initial_balance"`
				Color          string  `json:"color"`
				Icon           string  `json:"icon"`
				Emoji          string  `json:"emoji"`
				IsDefault      bool    `json:"is_default"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				if body.Name != "" {
					name = body.Name
				}
				if body.Type != "" {
					accType = body.Type
				}
				if body.Currency != "" {
					currency = body.Currency
				}
				if body.InitialBalance != 0 {
					initBalStr = fmt.Sprintf("%f", body.InitialBalance)
				}
				if body.Color != "" {
					color = body.Color
				}
				if body.Icon != "" {
					icon = body.Icon
				} else if body.Emoji != "" {
					icon = body.Emoji
				}
				if body.IsDefault {
					isDefault = true
				}
			}
		}

		if name == "" {
			jsonError(w, "account name is required", http.StatusBadRequest)
			return
		}

		initialBalance := 0.0
		if initBalStr != "" {
			if parsed, err := parseMoney(initBalStr); err == nil {
				initialBalance = parsed
			}
		}

		acc, err := app.DB.CreateAccount(username, name, accType, currency, color, icon, initialBalance, isDefault)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		jsonCreated(w, acc)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleAccountByID(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/accounts/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}

	if parts[0] == "transfer" {
		app.HandleAccountTransferAPI(w, r)
		return
	}
	if parts[0] == "transfers" {
		app.HandleAccountTransfersListAPI(w, r)
		return
	}

	id, err := strconv.Atoi(parts[0])
	if err != nil || id <= 0 {
		jsonError(w, "invalid account id", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		acc, err := app.DB.GetAccountByID(id, username)
		if err != nil {
			jsonError(w, err.Error(), http.StatusNotFound)
			return
		}
		jsonOK(w, acc)

	case http.MethodPut, http.MethodPost:
		_ = r.ParseMultipartForm(1 << 20)
		name := strings.TrimSpace(r.FormValue("name"))
		accType := strings.TrimSpace(r.FormValue("type"))
		currency := strings.TrimSpace(r.FormValue("currency"))
		initBalStr := strings.TrimSpace(r.FormValue("initial_balance"))
		color := strings.TrimSpace(r.FormValue("color"))
		icon := strings.TrimSpace(r.FormValue("icon"))
		if icon == "" {
			icon = strings.TrimSpace(r.FormValue("emoji"))
		}
		isDefaultStr := strings.TrimSpace(r.FormValue("is_default"))
		isDefault := isDefaultStr == "1" || strings.ToLower(isDefaultStr) == "true"

		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			var body struct {
				Name           string  `json:"name"`
				Type           string  `json:"type"`
				Currency       string  `json:"currency"`
				InitialBalance float64 `json:"initial_balance"`
				Color          string  `json:"color"`
				Icon           string  `json:"icon"`
				Emoji          string  `json:"emoji"`
				IsDefault      bool    `json:"is_default"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				if body.Name != "" {
					name = body.Name
				}
				if body.Type != "" {
					accType = body.Type
				}
				if body.Currency != "" {
					currency = body.Currency
				}
				if body.InitialBalance != 0 {
					initBalStr = fmt.Sprintf("%f", body.InitialBalance)
				}
				if body.Color != "" {
					color = body.Color
				}
				if body.Icon != "" {
					icon = body.Icon
				} else if body.Emoji != "" {
					icon = body.Emoji
				}
				if body.IsDefault {
					isDefault = true
				}
			}
		}

		if name == "" {
			jsonError(w, "account name is required", http.StatusBadRequest)
			return
		}

		initialBalance := 0.0
		if initBalStr != "" {
			if parsed, err := parseMoney(initBalStr); err == nil {
				initialBalance = parsed
			}
		}

		acc, err := app.DB.UpdateAccount(id, username, name, accType, currency, color, icon, initialBalance, isDefault)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonOK(w, acc)

	case http.MethodDelete:
		_ = r.ParseMultipartForm(1 << 20)
		reassignStr := strings.TrimSpace(r.FormValue("reassign_to"))
		if reassignStr == "" {
			reassignStr = strings.TrimSpace(r.URL.Query().Get("reassign_to"))
		}
		reassignID, _ := strconv.Atoi(reassignStr)

		deleted, err := app.DB.DeleteAccount(id, username, reassignID)
		if err != nil || !deleted {
			msg := "account not found or cannot be deleted"
			if err != nil {
				msg = err.Error()
			}
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		jsonOK(w, map[string]string{"status": "deleted"})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleAccountTransferAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	_ = r.ParseMultipartForm(1 << 20)
	fromID, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("from_account_id")))
	toID, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("to_account_id")))
	amountStr := strings.TrimSpace(r.FormValue("amount"))
	note := strings.TrimSpace(r.FormValue("note"))
	dateStr := strings.TrimSpace(r.FormValue("date"))

	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			FromAccountID int     `json:"from_account_id"`
			ToAccountID   int     `json:"to_account_id"`
			Amount        float64 `json:"amount"`
			Note          string  `json:"note"`
			Date          string  `json:"date"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			if body.FromAccountID > 0 {
				fromID = body.FromAccountID
			}
			if body.ToAccountID > 0 {
				toID = body.ToAccountID
			}
			if body.Amount > 0 {
				amountStr = fmt.Sprintf("%f", body.Amount)
			}
			if body.Note != "" {
				note = body.Note
			}
			if body.Date != "" {
				dateStr = body.Date
			}
		}
	}

	if fromID <= 0 || toID <= 0 {
		jsonError(w, "source and destination accounts are required", http.StatusBadRequest)
		return
	}
	if fromID == toID {
		jsonError(w, "source and destination accounts cannot be the same", http.StatusBadRequest)
		return
	}

	amount, err := parseMoney(amountStr)
	if err != nil || amount <= 0 {
		jsonError(w, "transfer amount must be greater than zero", http.StatusBadRequest)
		return
	}

	txDate := app.DB.now(username)
	if dateStr != "" {
		parsedDate, dateOK := parseFormDate(dateStr, app.DB.now(username))
		if !dateOK {
			jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		txDate = parsedDate
	}

	tr, err := app.DB.CreateAccountTransfer(username, fromID, toID, amount, note, txDate)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	jsonCreated(w, tr)
}

func (app *App) HandleAccountTransfersListAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	transfers, err := app.DB.GetAccountTransfers(username, 50)
	if err != nil {
		jsonError(w, "failed to fetch transfers", http.StatusInternalServerError)
		return
	}
	jsonOK(w, map[string]any{"transfers": transfers})
}

// ─── Split Expenses & Shared IOUs Handlers ─────────────────────────────────

func (app *App) HandleSplitsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		splits, err := app.DB.GetSplits(username)
		if err != nil {
			jsonError(w, "failed to get split expenses", http.StatusInternalServerError)
			return
		}
		if splits == nil {
			splits = []SplitExpense{}
		}
		jsonOK(w, map[string]any{"splits": splits})

	case http.MethodPost:
		type SplitReq struct {
			Title          string                  `json:"title"`
			TotalAmount    float64                 `json:"total_amount"`
			PayerName      string                  `json:"payer_name"`
			PayerIsUser    bool                    `json:"payer_is_user"`
			Category       string                  `json:"category"`
			Date           string                  `json:"date"`
			SplitType      string                  `json:"split_type"`
			Note           string                  `json:"note"`
			LogTransaction bool                    `json:"log_transaction"`
			AccountID      int                     `json:"account_id"`
			Participants   []SplitParticipantInput `json:"participants"`
		}

		var req SplitReq
		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				jsonError(w, "invalid JSON payload: "+err.Error(), http.StatusBadRequest)
				return
			}
		} else {
			_ = r.ParseMultipartForm(1 << 20)
			req.Title = r.FormValue("title")
			req.TotalAmount, _ = parseMoney(r.FormValue("total_amount"))
			req.PayerName = r.FormValue("payer_name")
			req.PayerIsUser = (r.FormValue("payer_is_user") == "1" || r.FormValue("payer_is_user") == "true")
			req.Category = r.FormValue("category")
			req.Date = r.FormValue("date")
			req.SplitType = r.FormValue("split_type")
			req.Note = r.FormValue("note")
			req.LogTransaction = (r.FormValue("log_transaction") == "1" || r.FormValue("log_transaction") == "true")
			req.AccountID, _ = strconv.Atoi(r.FormValue("account_id"))
			partsJSON := r.FormValue("participants")
			if partsJSON != "" {
				_ = json.Unmarshal([]byte(partsJSON), &req.Participants)
			}
		}

		if req.Title == "" || req.TotalAmount <= 0 {
			jsonError(w, "title and total amount must be specified", http.StatusBadRequest)
			return
		}
		if len(req.Participants) < 2 {
			jsonError(w, "at least 2 participants are required to split an expense", http.StatusBadRequest)
			return
		}

		var dt time.Time
		if req.Date != "" {
			parsedDate, dateOK := parseFormDate(req.Date, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			dt = parsedDate
		}
		if dt.IsZero() {
			dt = app.DB.now(username)
		}

		split, err := app.DB.CreateSplitExpense(
			username, req.Title, req.Category, req.Note,
			req.TotalAmount, dt, req.PayerName, req.PayerIsUser,
			req.SplitType, req.Participants, req.LogTransaction, req.AccountID,
		)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		jsonCreated(w, split)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleSplitByID(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/api/splits/")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		jsonError(w, "invalid split ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		split, err := app.DB.GetSplitByID(id, username)
		if err != nil {
			jsonError(w, "split expense not found", http.StatusNotFound)
			return
		}
		jsonOK(w, split)

	case http.MethodDelete:
		deleted, err := app.DB.DeleteSplit(id, username)
		if err != nil || !deleted {
			jsonError(w, "failed to delete split expense", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]any{"deleted": true, "id": id})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleSettlementOverviewAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	overview, err := app.DB.GetSettlementOverview(username)
	if err != nil {
		log.Printf("calculate settlements failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	jsonOK(w, overview)
}

func (app *App) HandleSettleContactDebtsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	type SettleReq struct {
		ContactName    string `json:"contact_name"`
		Mode           string `json:"mode"`
		AccountID      int    `json:"account_id"`
		LogTransaction bool   `json:"log_transaction"`
	}

	var req SettleReq
	contentType := r.Header.Get("Content-Type")
	if strings.Contains(contentType, "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			jsonError(w, "invalid JSON payload", http.StatusBadRequest)
			return
		}
	} else {
		_ = r.ParseMultipartForm(1 << 20)
		req.ContactName = r.FormValue("contact_name")
		req.Mode = r.FormValue("mode")
		req.AccountID, _ = strconv.Atoi(r.FormValue("account_id"))
		req.LogTransaction = (r.FormValue("log_transaction") == "1" || r.FormValue("log_transaction") == "true")
	}

	if req.ContactName == "" {
		jsonError(w, "contact name is required", http.StatusBadRequest)
		return
	}
	if req.Mode == "" {
		req.Mode = "full"
	}

	res, err := app.DB.SettleContactDebts(username, req.ContactName, req.Mode, req.AccountID, req.LogTransaction)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	jsonOK(w, res)
}

// ─── Net Worth & Asset / Liability Handlers ──────────────────────────────────

func (app *App) HandleNetWorthPage(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := app.DB.GetCurrency(username)
	prof, _ := app.DB.GetProfile(username)
	fullName := ""
	email := ""
	if prof != nil {
		fullName = prof.FullName
		email = prof.Email
	}

	overview, err := app.DB.GetNetWorthOverview(username)
	if err != nil {
		overview = &NetWorthOverview{
			Currency:        curr,
			AssetsList:      []NetWorthItem{},
			LiabilitiesList: []NetWorthItem{},
			CustomItems:     []CustomAssetLiability{},
			Trend:           []NetWorthTrendPoint{},
		}
	}

	data := struct {
		Username string
		FullName string
		Email    string
		Currency string
		Overview *NetWorthOverview
	}{
		Username: username,
		FullName: fullName,
		Email:    email,
		Currency: curr,
		Overview: overview,
	}

	app.renderTemplate(w, "net-worth.html", data)
}

func (app *App) HandleNetWorthAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	overview, err := app.DB.GetNetWorthOverview(username)
	if err != nil {
		log.Printf("request failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	jsonOK(w, overview)
}

func (app *App) HandleCustomAssetLiabilityAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		items, err := app.DB.GetCustomAssetLiabilities(username)
		if err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]any{"items": items})

	case http.MethodPost:
		var item CustomAssetLiability
		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
			if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
				jsonError(w, "invalid JSON payload", http.StatusBadRequest)
				return
			}
		} else {
			_ = r.ParseMultipartForm(1 << 20)
			item.Name = r.FormValue("name")
			item.Type = r.FormValue("type")
			item.Category = r.FormValue("category")
			item.Institution = r.FormValue("institution")
			item.Notes = r.FormValue("notes")
			item.Amount, _ = parseMoney(r.FormValue("amount"))
		}

		if strings.TrimSpace(item.Name) == "" {
			jsonError(w, "name is required", http.StatusBadRequest)
			return
		}
		if item.Amount < 0 {
			jsonError(w, "amount cannot be negative", http.StatusBadRequest)
			return
		}

		saved, err := app.DB.AddCustomAssetLiability(username, item)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "item": saved})

	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleCustomAssetLiabilityByIDAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 4 {
		jsonError(w, "invalid ID in path", http.StatusBadRequest)
		return
	}
	id, err := strconv.Atoi(pathParts[3])
	if err != nil || id <= 0 {
		jsonError(w, "invalid item ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		var item CustomAssetLiability
		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
			if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
				jsonError(w, "invalid JSON payload", http.StatusBadRequest)
				return
			}
		} else {
			_ = r.ParseMultipartForm(1 << 20)
			item.Name = r.FormValue("name")
			item.Type = r.FormValue("type")
			item.Category = r.FormValue("category")
			item.Institution = r.FormValue("institution")
			item.Notes = r.FormValue("notes")
			item.Amount, _ = parseMoney(r.FormValue("amount"))
		}

		saved, err := app.DB.UpdateCustomAssetLiability(username, id, item)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		jsonOK(w, map[string]any{"success": true, "item": saved})

	case http.MethodDelete:
		ok, err := app.DB.DeleteCustomAssetLiability(username, id)
		if err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !ok {
			jsonError(w, "item not found", http.StatusNotFound)
			return
		}
		jsonOK(w, map[string]any{"success": true})

	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ─── Receipt & Document OCR Scanner Handlers ────────────────────────────────

func (app *App) HandleReceiptsPage(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := app.DB.GetCurrency(username)
	prof, _ := app.DB.GetProfile(username)
	fullName := ""
	email := ""
	if prof != nil {
		fullName = prof.FullName
		email = prof.Email
	}

	receipts, summary, err := app.DB.GetReceipts(username)
	if err != nil {
		receipts = []Receipt{}
	}

	accounts, _ := app.DB.GetAccounts(username)
	cats, _ := app.DB.GetCategories(username)

	data := map[string]any{
		"Username":   username,
		"FullName":   fullName,
		"Email":      email,
		"Currency":   curr,
		"Receipts":   receipts,
		"Summary":    summary,
		"Accounts":   accounts,
		"Categories": cats,
	}

	app.renderTemplate(w, "receipts.html", data)
}

func (app *App) HandleReceiptsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		receipts, summary, err := app.DB.GetReceipts(username)
		if err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]any{
			"receipts": receipts,
			"summary":  summary,
		})
	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// HandleReceiptFile preserves receipt URLs while enforcing per-user ownership.
func (app *App) HandleReceiptFile(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/uploads/receipts/")
	if name == r.URL.Path || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		http.NotFound(w, r)
		return
	}
	var owned int
	err := app.DB.db.QueryRow("SELECT COUNT(*) FROM receipts WHERE username = ? AND file_path = ?", username, r.URL.Path).Scan(&owned)
	if err != nil {
		http.Error(w, "failed to load receipt", http.StatusInternalServerError)
		return
	}
	if owned == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	var data []byte
	err = app.DB.db.QueryRow("SELECT data FROM receipt_files WHERE file_path = ? AND username = ?", r.URL.Path, username).Scan(&data)
	if err == nil {
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		log.Printf("receipt file load failed: %v", err)
		http.Error(w, "failed to load receipt", http.StatusInternalServerError)
		return
	}
	// Receipts uploaded by older versions are still on disk.
	file, err := os.Open(filepath.Join("uploads", "receipts", name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, name, info.ModTime(), file)
}

const maxReceiptFileBytes = 10 << 20

// maxRequestBodyBytes caps every request body in App.ServeHTTP: most JSON and
// multipart endpoints otherwise decode fully unbounded bodies, letting a
// single request exhaust memory or fill the temp disk (even unauthenticated
// via /api/login). Handlers with tighter, payload-specific limits (receipt
// uploads, assistant chat) apply their own caps on top of this one.
const maxRequestBodyBytes = maxReceiptFileBytes + (1 << 20)

func receiptBodyError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		jsonError(w, "receipt upload exceeds size limit", http.StatusRequestEntityTooLarge)
	} else {
		jsonError(w, "invalid receipt payload", http.StatusBadRequest)
	}
}

// newReceiptPath returns a unique URL path for an uploaded receipt.
func newReceiptPath(username, ext string) string {
	cleanUser := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return -1
	}, username)
	if cleanUser == "" {
		cleanUser = "user"
	}
	return fmt.Sprintf("/uploads/receipts/receipt_%s_%d%s", cleanUser, time.Now().UnixNano(), ext)
}

func (app *App) HandleReceiptScanAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !app.receiptLimiter.Allow(username) {
		jsonError(w, "too many receipts at once, please wait a few minutes", http.StatusTooManyRequests)
		return
	}

	var originalFilename string
	var savedFilePath string
	var rawOCRText string
	var manualMerchant string
	var manualAmount float64
	var manualCategory string
	var fileData []byte

	contentType := r.Header.Get("Content-Type")

	if strings.Contains(contentType, "multipart/form-data") {
		// Bound the whole request, including multipart overhead and text fields.
		r.Body = http.MaxBytesReader(w, r.Body, maxReceiptFileBytes+(1<<20))
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			receiptBodyError(w, err)
			return
		}
		defer r.MultipartForm.RemoveAll()

		rawOCRText = r.FormValue("raw_ocr_text")
		manualMerchant = r.FormValue("merchant")
		manualCategory = r.FormValue("category")
		if amtStr := r.FormValue("amount"); amtStr != "" {
			manualAmount, _ = parseMoney(amtStr)
		}

		file, header, err := r.FormFile("file")
		if err == nil && file != nil {
			defer file.Close()
			if header.Size > maxReceiptFileBytes {
				jsonError(w, "receipt file exceeds 10 MiB", http.StatusRequestEntityTooLarge)
				return
			}
			originalFilename = filepath.Base(header.Filename)
			ext := strings.ToLower(filepath.Ext(originalFilename))
			allowedExts := map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".pdf": true}
			if !allowedExts[ext] {
				ext = ".jpg"
			}
			fileData, err = io.ReadAll(file)
			if err != nil {
				jsonError(w, "failed to read receipt file", http.StatusBadRequest)
				return
			}
			savedFilePath = newReceiptPath(username, ext)
		}
	} else {
		// JSON payload
		var req struct {
			ImageBase64 string  `json:"image_base64"`
			Filename    string  `json:"filename"`
			RawOCRText  string  `json:"raw_ocr_text"`
			Merchant    string  `json:"merchant"`
			Amount      float64 `json:"amount"`
			Category    string  `json:"category"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, int64(base64.StdEncoding.EncodedLen(maxReceiptFileBytes))+(1<<20))
		body, err := io.ReadAll(r.Body)
		if err != nil {
			receiptBodyError(w, err)
			return
		}
		if err := json.Unmarshal(body, &req); err != nil {
			receiptBodyError(w, err)
			return
		}

		rawOCRText = req.RawOCRText
		manualMerchant = req.Merchant
		manualAmount = req.Amount
		manualCategory = req.Category
		originalFilename = filepath.Base(req.Filename)
		if originalFilename == "" || originalFilename == "." {
			originalFilename = "scanned_receipt.jpg"
		}

		if req.ImageBase64 != "" {
			b64Data := req.ImageBase64
			ext := ".jpg"
			if idx := strings.Index(b64Data, ","); idx != -1 {
				header := b64Data[:idx]
				b64Data = b64Data[idx+1:]
				if strings.Contains(header, "png") {
					ext = ".png"
				} else if strings.Contains(header, "webp") {
					ext = ".webp"
				}
			}

			decoded, err := base64.StdEncoding.DecodeString(b64Data)
			if err != nil || len(decoded) == 0 {
				jsonError(w, "invalid receipt image", http.StatusBadRequest)
				return
			}
			if len(decoded) > maxReceiptFileBytes {
				jsonError(w, "receipt file exceeds 10 MiB", http.StatusRequestEntityTooLarge)
				return
			}
			fileData = decoded
			savedFilePath = newReceiptPath(username, ext)
		}
	}

	if savedFilePath == "" {
		savedFilePath = "/static/assets/imgs/sample_receipt.svg"
		if originalFilename == "" {
			originalFilename = "receipt.jpg"
		}
	}

	// Parse OCR text
	parsed := parseReceiptTextAt(rawOCRText, app.DB.now(username))

	// Apply manual overrides if present
	merchant := parsed.Merchant
	if manualMerchant != "" {
		merchant = manualMerchant
	}
	totalAmount := parsed.TotalAmount
	if manualAmount > 0 {
		totalAmount = manualAmount
	}
	category := parsed.SuggestedCategory
	if manualCategory != "" {
		category = manualCategory
	}

	// Save to DB
	receipt, err := app.DB.CreateReceiptWithFile(
		username,
		savedFilePath,
		fileData,
		originalFilename,
		merchant,
		totalAmount,
		parsed.TaxAmount,
		parsed.TipAmount,
		parsed.ReceiptDate,
		category,
		rawOCRText,
	)
	if err != nil {
		log.Printf("request failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"receipt": receipt,
		"parsed":  parsed,
	})
}

func (app *App) HandleParseReceiptTextAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Text string `json:"text"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	parsed := parseReceiptTextAt(req.Text, app.DB.now(username))
	jsonOK(w, map[string]any{
		"success": true,
		"parsed":  parsed,
	})
}

func (app *App) HandleReceiptByIDAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Path: /api/receipts/{id} or /api/receipts/{id}/convert
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 3 {
		jsonError(w, "invalid path", http.StatusBadRequest)
		return
	}

	id, err := strconv.Atoi(pathParts[2])
	if err != nil || id <= 0 {
		jsonError(w, "invalid receipt ID", http.StatusBadRequest)
		return
	}

	isConvert := len(pathParts) >= 4 && pathParts[3] == "convert"

	if isConvert && r.Method == http.MethodPost {
		var req struct {
			Amount    float64 `json:"amount"`
			Category  string  `json:"category"`
			Note      string  `json:"note"`
			TxnType   string  `json:"txn_type"`
			AccountID int     `json:"account_id"`
			Tags      string  `json:"tags"`
			Date      string  `json:"date"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		receipt, err := app.DB.GetReceiptByID(id, username)
		if err != nil {
			jsonError(w, "receipt not found", http.StatusNotFound)
			return
		}
		if receipt.TransactionID != 0 {
			jsonError(w, "receipt already converted to a transaction", http.StatusConflict)
			return
		}

		amount := req.Amount
		if !validMoney(amount) {
			jsonError(w, "invalid amount", http.StatusBadRequest)
			return
		}
		if amount <= 0 {
			amount = receipt.TotalAmount
		}
		if amount <= 0 {
			jsonError(w, "amount must be greater than zero", http.StatusBadRequest)
			return
		}

		category := req.Category
		if category == "" {
			category = receipt.SuggestedCategory
		}
		if category == "" {
			category = "food"
		}

		note := req.Note
		if note == "" {
			note = receipt.Merchant
		}

		txnType := req.TxnType
		if txnType != "income" && txnType != "expense" {
			txnType = "expense"
		}

		tags := req.Tags
		if tags == "" {
			tags = "#receipt"
		} else if !strings.Contains(tags, "#receipt") {
			tags += ", #receipt"
		}

		var txDate time.Time
		if req.Date != "" {
			parsedDate, dateOK := parseFormDate(req.Date, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			txDate = parsedDate
		}
		if txDate.IsZero() && receipt.ReceiptDate != nil {
			txDate = *receipt.ReceiptDate
		}
		if txDate.IsZero() {
			txDate = app.DB.now(username)
		}

		txID, err := app.DB.AddTransactionWithReceipt(
			username,
			amount,
			category,
			note,
			txnType,
			tags,
			req.AccountID,
			receipt.FilePath,
			txDate,
		)
		if err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}

		// An unlinked receipt could be saved again, counting the expense twice,
		// so take the transaction back and let the person retry.
		if err := app.DB.LinkReceiptToTransaction(id, txID, username); err != nil {
			log.Printf("link receipt failed: %v", err)
			if _, err := app.DB.DeleteTransaction(txID, username); err != nil {
				log.Printf("undo receipt transaction %d failed: %v", txID, err)
			}
			jsonError(w, "could not save this receipt, please try again", http.StatusInternalServerError)
			return
		}

		jsonOK(w, map[string]any{
			"success":        true,
			"transaction_id": txID,
			"receipt_id":     id,
		})
		return
	}

	switch r.Method {
	case http.MethodGet:
		receipt, err := app.DB.GetReceiptByID(id, username)
		if err != nil {
			jsonError(w, "receipt not found", http.StatusNotFound)
			return
		}
		jsonOK(w, receipt)

	case http.MethodDelete:
		if err := app.DB.DeleteReceipt(id, username); err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]any{"success": true})

	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ─── Step 11: Cash Flow Forecasting & Runway Predictor Handlers ─────────────────

func (app *App) HandleForecastPage(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	curr := "₦"
	fullName := ""
	email := ""
	if prof, err := app.DB.GetProfile(username); err == nil && prof != nil {
		if prof.Currency != "" {
			curr = prof.Currency
		}
		fullName = prof.FullName
		email = prof.Email
	}

	forecast, err := app.DB.GenerateCashFlowForecast(username, WhatIfSimulationParams{TimeframeDays: 30})
	if err != nil {
		log.Printf("error generating forecast: %v", err)
	}

	incomes, _ := app.DB.GetRecurringIncomes(username)
	subs, _ := app.DB.GetSubscriptions(username)
	accounts, _ := app.DB.GetAccounts(username)
	settings, _ := app.DB.GetCashFlowSettings(username)

	data := map[string]any{
		"Username":      username,
		"FullName":      fullName,
		"Email":         email,
		"Currency":      curr,
		"Forecast":      forecast,
		"Incomes":       incomes,
		"Subscriptions": subs,
		"Accounts":      accounts,
		"Settings":      settings,
	}

	app.renderTemplate(w, "forecast.html", data)
}

func (app *App) HandleForecastAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodGet {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()
	timeframe := 30
	if tf, err := strconv.Atoi(q.Get("timeframe")); err == nil && (tf == 30 || tf == 60 || tf == 90) {
		timeframe = tf
	}

	discretionaryPct := 0.0
	if pct, err := parseMoney(q.Get("discretionary_pct")); err == nil {
		discretionaryPct = pct
	}

	incomeChange := 0.0
	if inc, err := parseMoney(q.Get("income_change")); err == nil {
		incomeChange = inc
	}

	plannedAmt := 0.0
	if pa, err := parseMoney(q.Get("planned_expense_amount")); err == nil {
		plannedAmt = pa
	}
	plannedDate := q.Get("planned_expense_date")
	plannedTitle := q.Get("planned_expense_title")

	safetyOverride := 0.0
	if so, err := parseMoney(q.Get("safety_buffer")); err == nil {
		safetyOverride = so
	}

	var excludedSubs []int
	if ex := q.Get("excluded_subs"); ex != "" {
		for _, part := range strings.Split(ex, ",") {
			if id, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
				excludedSubs = append(excludedSubs, id)
			}
		}
	}

	params := WhatIfSimulationParams{
		TimeframeDays:         timeframe,
		DiscretionarySpendPct: discretionaryPct,
		IncomeChangeMonthly:   incomeChange,
		PlannedExpenseAmount:  plannedAmt,
		PlannedExpenseDate:    plannedDate,
		PlannedExpenseTitle:   plannedTitle,
		SafetyBufferOverride:  safetyOverride,
		ExcludedSubIDs:        excludedSubs,
	}

	forecast, err := app.DB.GenerateCashFlowForecast(username, params)
	if err != nil {
		log.Printf("request failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	jsonOK(w, forecast)
}

func (app *App) HandleForecastSimulateAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var params WhatIfSimulationParams
	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if !validMoney(params.PlannedExpenseAmount) || !validMoney(params.IncomeChangeMonthly) || !validMoney(params.DiscretionarySpendPct) {
		jsonError(w, "invalid amount", http.StatusBadRequest)
		return
	}

	forecast, err := app.DB.GenerateCashFlowForecast(username, params)
	if err != nil {
		log.Printf("request failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	jsonOK(w, forecast)
}

func (app *App) HandleForecastSettingsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		settings, err := app.DB.GetCashFlowSettings(username)
		if err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		jsonOK(w, settings)

	case http.MethodPost, http.MethodPut:
		var req struct {
			SafetyBuffer           float64 `json:"safety_buffer"`
			DiscretionaryDailyBurn float64 `json:"discretionary_daily_burn"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			jsonError(w, "invalid json payload", http.StatusBadRequest)
			return
		}

		if !validMoney(req.SafetyBuffer) || !validMoney(req.DiscretionaryDailyBurn) {
			jsonError(w, "invalid amount", http.StatusBadRequest)
			return
		}
		if err := app.DB.SaveCashFlowSettings(username, req.SafetyBuffer, req.DiscretionaryDailyBurn); err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]any{"success": true, "safety_buffer": req.SafetyBuffer, "discretionary_daily_burn": req.DiscretionaryDailyBurn})

	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleForecastIncomesAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		incomes, err := app.DB.GetRecurringIncomes(username)
		if err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		jsonOK(w, incomes)

	case http.MethodPost:
		var req struct {
			Name        string  `json:"name"`
			Amount      float64 `json:"amount"`
			Frequency   string  `json:"frequency"`
			NextPayDate string  `json:"next_pay_date"`
			Category    string  `json:"category"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			req.Name = r.FormValue("name")
			req.Amount, _ = parseMoney(r.FormValue("amount"))
			req.Frequency = r.FormValue("frequency")
			req.NextPayDate = r.FormValue("next_pay_date")
			req.Category = r.FormValue("category")
		}

		if strings.TrimSpace(req.Name) == "" {
			jsonError(w, "income stream name is required", http.StatusBadRequest)
			return
		}
		if !validPositiveMoney(req.Amount) {
			jsonError(w, "amount must be greater than zero", http.StatusBadRequest)
			return
		}

		payDate := app.DB.now(username)
		if req.NextPayDate != "" {
			parsedDate, dateOK := parseFormDate(req.NextPayDate, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			payDate = parsedDate
		}

		income, err := app.DB.CreateRecurringIncome(username, req.Name, req.Frequency, req.Category, req.Amount, payDate)
		if err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}

		jsonCreated(w, income)

	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleForecastIncomeByIDAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/forecast/incomes/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}

	id, err := strconv.Atoi(parts[0])
	if err != nil {
		jsonError(w, "invalid income id", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodPut:
		var req struct {
			Name        string  `json:"name"`
			Amount      float64 `json:"amount"`
			Frequency   string  `json:"frequency"`
			NextPayDate string  `json:"next_pay_date"`
			Category    string  `json:"category"`
			Status      string  `json:"status"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			jsonError(w, "invalid json payload", http.StatusBadRequest)
			return
		}

		if !validPositiveMoney(req.Amount) {
			jsonError(w, "amount must be greater than zero", http.StatusBadRequest)
			return
		}

		payDate := app.DB.now(username)
		if req.NextPayDate != "" {
			parsedDate, dateOK := parseFormDate(req.NextPayDate, app.DB.now(username))
			if !dateOK {
				jsonError(w, "invalid date, use YYYY-MM-DD", http.StatusBadRequest)
				return
			}
			payDate = parsedDate
		}

		if err := app.DB.UpdateRecurringIncome(id, username, req.Name, req.Frequency, req.Category, req.Status, req.Amount, payDate); err != nil {
			if errors.Is(err, errIncomeNotFound) {
				jsonError(w, err.Error(), http.StatusNotFound)
				return
			}
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]any{"success": true})

	case http.MethodDelete:
		if err := app.DB.DeleteRecurringIncome(id, username); err != nil {
			log.Printf("request failed: %v", err)
			jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]any{"success": true})

	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ─── Step 12: AI Settings Handlers ───────────────────────────────────────────

func (app *App) HandleAISettingsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, assistantMaxBodyBytes)

	switch r.Method {
	case http.MethodGet:
		settings, err := app.DB.GetAISettings(username)
		if err != nil {
			jsonError(w, "failed to load AI settings", http.StatusInternalServerError)
			return
		}
		maskedKey := ""
		if len(settings.APIKey) > 8 {
			maskedKey = settings.APIKey[:4] + "••••••••" + settings.APIKey[len(settings.APIKey)-4:]
		} else if settings.APIKey != "" {
			maskedKey = "••••••••"
		}
		jsonOK(w, map[string]any{
			"provider": settings.Provider,
			"has_key":  settings.APIKey != "",
			"api_key":  maskedKey,
			"model":    settings.Model,
		})

	case http.MethodPost:
		var req struct {
			Provider string `json:"provider"`
			APIKey   string `json:"api_key"`
			Model    string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}

		switch req.Provider {
		case "hybrid", "gemini", "local":
		default:
			jsonError(w, "choose Spendly AI, your own Gemini key or offline", http.StatusBadRequest)
			return
		}
		apiKey := strings.TrimSpace(req.APIKey)
		if strings.Contains(apiKey, "••") {
			current, err := app.DB.GetAISettings(username)
			if err != nil {
				jsonError(w, "failed to load AI settings", http.StatusInternalServerError)
				return
			}
			apiKey = current.APIKey
		}
		if req.Provider == "gemini" && strings.HasPrefix(apiKey, "sk-") {
			jsonError(w, errNotGeminiKey, http.StatusBadRequest)
			return
		}
		if req.Provider == "gemini" && apiKey == "" {
			jsonError(w, "paste your Gemini key first", http.StatusBadRequest)
			return
		}

		if err := app.DB.SaveAISettings(username, req.Provider, apiKey, req.Model); err != nil {
			jsonError(w, "failed to save AI settings", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]string{"status": "ok"})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (app *App) HandleAITestKeyAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// The test endpoint triggers real provider round-trips, so meter it per
	// account to prevent quota abuse via repeated calls.
	if !app.assistantLimiter.Allow(username) {
		jsonError(w, "you're sending requests too quickly, please wait a few minutes", http.StatusTooManyRequests)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, assistantMaxBodyBytes)

	var req struct {
		Provider string `json:"provider"`
		APIKey   string `json:"api_key"`
		Model    string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	settings := &AISettings{Provider: req.Provider, APIKey: strings.TrimSpace(req.APIKey), Model: req.Model}
	if strings.Contains(settings.APIKey, "••") {
		current, err := app.DB.GetAISettings(username)
		if err != nil {
			jsonError(w, "failed to load AI settings", http.StatusInternalServerError)
			return
		}
		settings.APIKey = current.APIKey
	}
	if strings.EqualFold(req.Provider, "gemini") && settings.APIKey == "" {
		jsonError(w, "paste your Gemini key first", http.StatusBadRequest)
		return
	}
	if strings.EqualFold(req.Provider, "gemini") && strings.HasPrefix(settings.APIKey, "sk-") {
		jsonError(w, errNotGeminiKey, http.StatusBadRequest)
		return
	}
	model, ok := assistantModel(settings)
	if !ok {
		jsonOK(w, map[string]any{"success": false, "error": errNoAIKey})
		return
	}
	// The same kind of request as a real chat, so a pass here means chat works too.
	ping := func(p geminiProvider, tools []toolDef) error {
		start := time.Now()
		_, err := p.Run(
			"You are a connectivity check. Do not call any tool. Reply with exactly: OK",
			[]assistantMessage{{Role: "user", Content: "ping"}},
			tools,
			func(toolCall) any { return map[string]any{"error": "not available in a test"} },
		)
		log.Printf("[Assistant] key test: %s, %d tools, %.1fs, error: %v", p.model, len(tools), time.Since(start).Seconds(), err)
		return err
	}
	start := time.Now()
	if err := ping(model, assistantTools); err != nil {
		reason := failureReason(err)
		// Google answered with a fault or not at all: find out whether the size of the
		// request or the model is the cause. Only the test does this; chat never
		// changes model by itself.
		if geminiUnwell(err) && time.Since(start) < 35*time.Second {
			model.probe = true
			other := model
			other.model = otherGeminiModel
			if model.model == otherGeminiModel {
				other.model = defaultGeminiModel
			}
			var wg sync.WaitGroup
			var shortErr, otherErr error
			wg.Add(2)
			go func() { defer wg.Done(); shortErr = ping(model, nil) }()
			go func() { defer wg.Done(); otherErr = ping(other, assistantTools) }()
			wg.Wait()
			outcome := func(err error) string {
				if err == nil {
					return "worked."
				}
				return "failed: " + failureReason(err)
			}
			reason += " Extra checks: a short message to " + model.model + " " + outcome(shortErr) +
				" A full message to " + other.model + " " + outcome(otherErr)
		}
		jsonOK(w, map[string]any{"success": false, "error": reason})
		return
	}

	jsonOK(w, map[string]any{
		"success": true,
		"message": "Connection verified!",
		"seconds": fmt.Sprintf("%.1f", time.Since(start).Seconds()),
	})
}
