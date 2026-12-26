# Spendly — Modern Personal Finance & Budget Tracker

Spendly is a fast, responsive, and intuitive personal budget tracking web application built with Go, Vanilla CSS, and modern interactive analytics.

---

## ✨ Features

- **Executive KPI Cards**: Real-time overview of Total Balance, Monthly Income, Monthly Expenses, and Savings Rate %.
- **Visual Analytics**: Interactive Category Expense Donut Chart & 6-month historical Cash Flow Bar Chart powered by Chart.js.
- **Monthly Category Budgets**: Set spending caps per category with color-coded progress bars (<80% green, 80–99% amber, ≥100% red alert).
- **Frictionless Transactions**:
  - Custom date selection (backdate or schedule transactions).
  - 9 pre-configured category buckets with emojis.
  - Live client-side search by note, merchant, or category.
  - Instant filters by Type (All / Income / Expense) and Category.
- **Data Portability**: 1-click CSV export (`/api/export`) for spreadsheets.
- **Multi-Currency**: Toggle between `₦` (NGN), `$` (USD), `€` (EUR), and `£` (GBP).
- **Turso / libSQL Cloud Database**: Permanent serverless database that never sleeps or wipes data.
- **Installable app (PWA)**: Install Spendly from the account menu. It opens full screen with its own icon. It needs the internet: only design files are kept on the device, never your figures.
- **Health check**: `/healthz` answers 503 when the database cannot be read. `.github/workflows/uptime.yml` checks the live site every 15 minutes and GitHub emails the owner when it fails.
- **Spendly Assistant**: A ✨ chat on every page that explains your spending, budgets, goals, debts and bills, compares periods and runs what-if checks. All figures come from the app's own calculations, not the model's guesses. It can draft changes in every part of the app (transactions, budgets, goals, debts, splits, bills, categories, wallets, transfers, regular income, net worth, receipts, name and currency), several at a time. Nothing is saved until you tap **Confirm**; confirmed changes go through the same API as the app's own buttons. It cannot change passwords or email, or delete the account. Built to the AI Behaviour Specification. It uses Google Gemini only (Helium first, then 3.5 Flash-Lite and 4 Hydrogen when Google is slow or busy), says plainly when Gemini can't answer, and is limited to 30 messages per 10 minutes per user.
- **Assistant memory & language**: The assistant remembers goals and preferences only after you approve them, and never stores PINs, passwords or card numbers. You can view, edit or delete what it remembers from 🧠 in the chat. The same panel sets its reply language (13 languages, including Hausa, Yoruba, Igbo and Nigerian Pidgin).
- **Assistant voice**: Tap 🎤 to ask by voice, and turn on spoken replies with a choice of the voices installed on your device (from 🧠). It uses the browser's built-in speech features, so it costs nothing extra. Typing always works, and the assistant says clearly when voice input, a language or a voice isn't available. In Chrome, voice input is processed by Google's speech service.
- **Hardened Security**: bcrypt password hashing (older hashes upgrade on login), with persistent sessions across server reboots.

---

## 🚀 Getting Started

### Local Development

1. Ensure Go 1.25+ is installed.
2. Run the application:
   ```bash
   go run .
   ```
   *(Without environment variables, Spendly automatically falls back to a local SQLite database `spendly.db`)*
3. Open [http://localhost:8080](http://localhost:8080) in your browser.

### Offline ledger on your phone

Sign in online once and load Dashboard or Transactions. Spendly prepares a device copy automatically; use the same browser or installed app later. Dashboard and Transactions keep their normal controls without a connection. You can add, edit or remove ordinary transactions, record same-currency wallet transfers, and add or update wallets. You can delete an empty, non-default wallet offline; moving an active wallet's activity requires a connection. Receipts, linked transactions, and other cloud-only actions need a connection. Summary widgets outside the ledger may show the last online figures.

New changes update the device ledger immediately. Spendly retries queued changes automatically on reconnection while open, or on the next launch. No background sync is promised while the app is closed. A change that no longer matches the server stays in **Transactions** for review rather than overwriting newer data. If your session expired, sign back into the original account. Drafts created with the previous **Offline entries** screen remain recoverable by opening `/offline` directly in the browser where they were saved and are not silently posted by this upgrade.

Dashboard and Transactions store a local copy of your financial data in IndexedDB so the usual screens can work offline. Use a trusted device: browser storage isn't a backup, can be cleared by the browser or user, and may be accessible to someone with access to the device. Use the account menu to disable offline storage on the device. Signing out locks that ledger and keeps queued work for the original account. Only public page shells and static assets go in the service-worker cache. HTTPS or localhost is required.

For a local end-to-end check, install Python Playwright and its Chromium browser, start Spendly with a disposable database, and run `SPENDLY_TEST_URL=http://127.0.0.1:8080 python scripts/test-offline-ledger.py`. The test creates a synthetic account and exercises reconnection and conflict handling.

### Styles (Tailwind CSS)

Pages use a compiled stylesheet, `internal/app/templates/css/tailwind.css`, built from `tailwind.config.js` with the Tailwind standalone CLI (no Node project needed). After changing classes in any template or script, rebuild and commit it:

```bash
./scripts/build-css.sh
```

The script downloads a pinned, checksum-verified Tailwind CLI (v3.4.17) into `.cache/` the first time.

### Running Tests

```bash
go test -v ./...
```

To also run the assistant's behaviour checks against the real Gemini model (the spec's example scenarios; costs a few API calls):

```bash
SPENDLY_LIVE_AI=1 GEMINI_API_KEY=your-key go test -run TestAssistantLiveGemini -v ./internal/app/
```

---

## ⚡ Deployment: Vercel + Turso (100% Free Forever)

This repository is pre-configured for instant **Vercel** serverless deployment with a cloud **Turso (libSQL)** database.

### Step 1: Create a Free Turso Database (Takes 60 seconds)

1. Go to [turso.tech](https://turso.tech/) and sign in with GitHub.
2. In the Turso dashboard (or CLI), create a database:
   ```bash
   # Or create directly via web dashboard at app.turso.tech
   turso db create spendly-db
   ```
3. Copy your **Database URL** (e.g. `libsql://spendly-db-yourname.turso.io`) and generate an **Auth Token**:
   ```bash
   turso db tokens create spendly-db
   ```

### Step 2: Deploy to Vercel

1. Push your repository to GitHub.
2. In the [Vercel Dashboard](https://vercel.com/dashboard), click **Add New...** > **Project** and import this repository.
3. In **Environment Variables**, add:
   - `TURSO_DATABASE_URL`: `libsql://spendly-db-yourname.turso.io`
   - `TURSO_AUTH_TOKEN`: your generated token
   - `GEMINI_API_KEY`: *(Recommended)* Gemini API key for the Spendly Assistant. Use a **paid-tier** key: on Google's free tier, prompts (users' financial data) may be used to improve Google's products and read by human reviewers.
   - `GEMINI_MODEL`: *(Optional)* overrides the assistant's first-choice Gemini model (default `gemini-helium`).
   - `ALLOWED_ORIGINS`: *(Optional)* comma-separated exact origins allowed to call the API cross-origin (e.g. `https://app.example.com`). The app's own host and `spendly.app` are always allowed.
   - `APP_BASE_URL`, `SMTP_HOST`, `MAIL_FROM`: *(Recommended)* turn on password reset by email. See [Password reset email](#password-reset-email).
4. Click **Deploy**.

Vercel will build the Go serverless function and launch your application at a permanent URL like `https://spendly.vercel.app`!

### Password reset email

Users can only reset a forgotten password when all of these are set; until then the
"Forgot password?" page tells them it isn't available.

- `APP_BASE_URL`: the public address of the app, e.g. `https://spendly.example.com` (HTTPS, except on localhost).
- `SMTP_HOST` and `MAIL_FROM`: your mail provider's server and the sender, e.g. `Spendly <no-reply@example.com>`.
- `SMTP_PORT`: *(Optional)* default `587` (STARTTLS); `465` uses TLS from the start.
- `SMTP_USERNAME` and `SMTP_PASSWORD`: *(Optional)* sign-in details for the mail server.

Links work once and expire after 10 minutes.

### Reverse proxy configuration

On Vercel, rate limits use the visitor address Vercel provides, with nothing to set
up. Elsewhere, they use the network peer address by default and ignore
forwarding headers. If you deploy behind a reverse proxy, set
`TRUSTED_PROXY_CIDRS` to a comma-separated list of that proxy's IP ranges (for
example, `127.0.0.1/32,::1/128` for a local proxy). Only include ranges you control;
the proxy must overwrite `X-Real-IP` and append or overwrite `X-Forwarded-For`.
The application walks the forwarded chain from right to left to find the client.

Receipt uploads accept files up to 10 MiB, though your host may allow less (Vercel
limits a request to about 4.5 MB). Files are stored in the database, so they are
kept and backed up with everything else. Receipt URLs require the owner's
session and are not publicly shareable. Choosing **Offline** in the
assistant's settings (the gear in the chat) means no chat or financial data is
sent to Google. The other choices use the site's Gemini key or the user's own.
