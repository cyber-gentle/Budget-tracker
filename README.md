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
- **Spendly Assistant**: A ✨ chat on every page that explains your spending, budgets, goals, debts and bills, compares periods and runs what-if checks. All figures come from the app's own calculations, not the model's guesses. It can draft changes in every part of the app (transactions, budgets, goals, debts, splits, bills, categories, wallets, transfers, regular income, net worth, receipts, name and currency), several at a time. Nothing is saved until you tap **Confirm**; confirmed changes go through the same API as the app's own buttons. It cannot change passwords or email, or delete the account. Built to the AI Behaviour Specification. It uses Gemini 3.8 Flash, falls back to Groq's free models and then an offline parser, and is limited to 30 messages per 10 minutes per user.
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
   - `GEMINI_MODEL`: *(Optional)* overrides the assistant's Gemini model (default `gemini-3.8-flash`).
   - `GROQ_API_KEY`: *(Optional)* free Groq Cloud API key, used for server-side AI parsing and as the assistant's fallback (`llama-3.3-70b-versatile`, then `llama-3.1-8b-instant`)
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

Links work once and expire after one hour.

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
session and are not publicly shareable. Selecting **Smart NLP (Offline)** keeps
the assistant local even when `GEMINI_API_KEY` or `GROQ_API_KEY` is configured: no
chat or financial data is sent to a remote model. All other choices may use the
server's keys, including as a fallback when a user's own key fails.
