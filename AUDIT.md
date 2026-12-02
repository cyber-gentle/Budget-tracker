# Spendly — Full Project Audit

Date: 2026-12-01 · Scope: security, correctness, code health, tests, dependencies, deployment config.

## Summary

> **Update (2026-12-02):** All five High findings below are fixed and committed
> (`319c9fd` CORS, `0789939` DeleteSplit, `1e56a86` atomic money mutations,
> `516f446` body cap, `39153d7` server timeouts), each with regression tests.
> Full suite passes with `-race`.
>
> **Update (2026-12-02, phase 2):** Medium findings fixed: logout CSRF
> (`9a39eaf`), AI endpoint rate limits + body caps (`be1d455`), Gemini key in
> header + provider error body caps (`e6eb7bf`), account ownership on
> transaction writes (`aaee6b5`), NaN/Inf money guard (`33e3f14`), CSV formula
> injection + username charset (`86c7cf0`), CSP directives (`a05da2b`).
> **Update (2026-12-02, phase 3):** Correctness hardening fixed: DB read
> error propagation + rows.Err() checks across all 18 result-set loops
> (`da6de4a`), transactional multi-step deletes and default-account swaps
> (`84b297b`), buffered template rendering (`b2f81c5`), unparseable dates
> rejected with 400 instead of silently saved as today (`a6614d6`), raw
> database errors no longer returned to clients (`2ffd194`), migration
> errors abort startup (`8d189d6`).
>
> **Update (2026-12-02, phase 4):** Housekeeping fixed: x/crypto v0.59.0 +
> x/net v0.63.0 (`5c090e8`), WAL + busy_timeout applied to every local
> SQLite connection (`ebefe57`, also fixes a real SQLITE_BUSY race), Docker
> runs as non-root and uploads are 0700/0600 (`38fb217`), expired-session
> janitor + missing sample-receipt asset fixed (`b5ed5b7`), CI workflow
> (`fa1655f`).
>
> **Update (2026-12-02, phase 5 — feature slim-down):** Removed the AI
> quick-save system; the Spendly Assistant is now the single natural-language
> entry point. Deleted: `ParseAITransaction` and its remote engines
> (`parseWithServerGroq`, `callGroqModel`, `parseWithGemini`,
> `parseWithOpenAI`, `normalizeAIParsed`) from `ai.go`; the
> `POST /api/ai/parse` and `POST /api/ai/quick-save` endpoints; the
> dashboard quick-save panel, its tabs and voice plumbing; the voice
> auto-fill cards in the dashboard and transactions add-transaction modals;
> and the auto-save setting end to end (the `ai_settings.auto_save` column
> remains in the schema — migrations are additive-only — and is written as
> 0). `POST /api/ai/test-key` now runs its connectivity check through the
> assistant's provider classes (`geminiProvider` / `openAICompatProvider`).
> Kept: `AISettings` (provider/key/model), the settings and test-key
> endpoints, and `parseWithLocalNLP` (the assistant's offline fallback).
> Net −1,580 lines. Full suite passes with `-race`.
>
> **Update (2026-12-02, phase 6 — professional UI pass):** Removed every
> emoji from the UI (442 occurrences across 12 template files) and replaced
> data-driven icons with tinted initial chips: categories, wallets, goals,
> net-worth items, forecast events and report rows now render a rounded
> square with the entity's first letter on its own palette colour
> (`window.SpendlyIcons` in the new `js/icons.js`, loaded on every page).
> Emoji pickers removed from the category, wallet and goal forms; the goal,
> category and wallet emoji fields are no longer populated (schema columns
> remain — migrations are additive-only) and DB seed defaults are now
> empty strings. The assistant's floating action button, mic and icon
> buttons use inline stroke SVGs. Monochrome typographic glyphs (`✓` `✕`)
> are kept for toasts and close buttons. Merged with the design-system
> refactor (`.btn-primary`/`.card` components, `surface` colour tokens,
> shared `head-common` template) and rebuilt `tailwind.css`.
>
> Still open: CSRF tokens for state-changing endpoints (SameSite=Lax is the
> only protection), per-process rate limiter on serverless, case-insensitive
> username uniqueness race, mixed timestamp comparisons, N+1 performance,
> raw session token in login/signup JSON body, and the remaining Low items.

The codebase is in good overall shape: the full test suite passes, `go build`/`go vet`/`gofmt` are clean, no secrets are committed, SQL is fully parameterized (zero injection found), auth uses bcrypt with timing-safe compares, and the AI assistant's propose/confirm design is genuinely safe (tools never write; every tool call is username-scoped; the confirm endpoint re-validates server-side).

The main risks cluster in three areas: **cross-origin trust** (wildcard extension CORS, missing CSRF defense-in-depth), **concurrency/atomicity** (check-then-act races on money fields, non-transactional multi-step deletes), and **resource limits** (no request body caps, no server timeouts, rate limiter bypass on some AI endpoints).

## ✅ What's healthy

- Build, vet, fmt, tests all pass; no committed secrets or hardcoded keys.
- **No SQL injection anywhere** — every query uses `?` placeholders; timeframes/ranges handled in Go, never string-concatenated.
- **IDOR mostly prevented** — by-ID reads/updates/deletes scope on `username`; transfers validate both accounts; receipt serving checks ownership; path traversal is blocked in receipt and static handlers.
- **Sessions**: 256-bit random tokens, bcrypt hashing (legacy hashes upgrade on login), constant-time comparison.
- **AI assistant**: propose/confirm split is real; client can't inject `system` turns; model output clamped against user's real data; memory hygiene rejects card numbers/credentials; no SSRF (no user-controlled URLs fetched).
- **Infra**: pinned + checksum-verified Tailwind CLI, additive-only migrations, sensible `.gitignore`.
- Uploads: `MaxBytesReader` + extension allowlist + server-generated filenames.

## 🔴 High

| # | Location | Issue |
|---|----------|-------|
| H1 | `handlers.go:51–53, 155–158` | **Wildcard extension CORS with credentials.** CORS accepts any `chrome-extension://` / `moz-extension://` origin and reflects it with `Allow-Credentials: true`. Any installed browser extension can make credentialed cross-origin `fetch()` calls to every `/api/*` route and read/modify the signed-in user's financial data. Restrict to explicit extension IDs (or drop extension support). |
| H2 | `db.go:4085` | **IDOR — unscoped delete in `DeleteSplit`.** `DELETE FROM split_participants WHERE split_id = ?` has no `username` filter and runs *before* the ownership-verifying delete. Any authenticated user can destroy another user's split participant records. |
| H3 | `db.go:2340–2357, 2425–2446, 1668–1698, 1942–1989` | **Check-then-act races on money.** `DepositToGoal`, `WithdrawFromGoal`, `RecordDebtPayment`, `PaySubscription` do SELECT → compute in Go → blind `UPDATE ... SET x = ?`. Two concurrent withdrawals both pass the `amount > saved_amount` check and drive the balance negative; concurrent payments double-apply or double-advance `next_due_date`. Use atomic guards (`SET x = x - ? WHERE x >= ?`) inside the existing transactions. |
| H4 | ~48 endpoints, e.g. `handlers.go:2005, 2085, 2205, 2321…` | **No request body size limits.** JSON endpoints decode unbounded bodies into memory; `ParseMultipartForm` spills unlimited excess to temp files. Trivial memory/disk DoS by any client, including unauthenticated via `/api/login` and `/api/signup`. Wrap in `http.MaxBytesReader` (global middleware would be simplest). |
| H5 | `main.go:28–31` | **`http.Server` has no timeouts** (`ReadHeaderTimeout`/`ReadTimeout`/`WriteTimeout`/`IdleTimeout`) → slowloris and idle-connection exhaustion are unmitigated server-wide. |

## 🟠 Medium

**Security**
- `handlers.go:311–322, 568–575` — No CSRF tokens; sole protection is `SameSite=Lax`. Concretely exploitable now: `GET /api/logout` has no method or auth check, so a cross-site top-level navigation logs the user out.
- `handlers.go:3659–3683, 3685–3770, 3829–3886` — `/api/ai/parse`, `/api/ai/quick-save`, `/api/ai/test-key` use the shared `GROQ_API_KEY` with **no rate limit** and no body cap; any authenticated user can burn the shared AI quota unboundedly.
- `ai.go:315, 378` — Gemini API key is passed in the URL query string; raw transport errors (containing the full URL with the key) reach the client via `/api/ai/test-key`. Use the `x-goog-api-key` header like `assistant_llm.go` does.
- `handlers.go:631 → db.go:643–645` — `account_id` is inserted with no ownership validation; transactions can reference another user's account.
- `handlers.go:1066–1092` — CSV export: user-controlled note/tags/category written raw into cells → **spreadsheet formula injection** (`=HYPERLINK(…)`, `=cmd|…`). Also username is interpolated into `Content-Disposition` without charset validation, and signup enforces no username charset/length limits.
- `handlers.go:163–168` — CSP is only `frame-ancestors`; no `default-src`/`script-src`/`object-src`, so CSP contributes ~zero XSS defense-in-depth.
- `ratelimit.go` — Limiter is per-process in-memory, but the README recommends Vercel serverless: effective cap multiplies per warm instance and resets on restart. Cleanup ticker goroutines are never stopped; the sessions table grows unboundedly (lazy expiry only, no index on `sessions.username`).

**Correctness / data integrity**
- `db.go:2819–2880` — `GetAccounts` swallows aggregate-query errors inside `if err == nil` blocks: on failure, balances silently degrade to `initial_balance` and transfers are ignored, returned as HTTP 200.
- `db.go:835–846, 1495, 1825, 2221, 2908` — NaN/Infinity pass `x <= 0` checks into REAL columns (`SetBudget`, `CreateDebt`, `AddSubscription`, `CreateGoal`); `CreateAccount`'s initial balance has no validation at all.
- `db.go:3043–3077, 2317–2324, 2703–2724, 4082–4093` — Multi-step deletes (reassign children, then delete parent) are not wrapped in transactions and child-op errors are discarded (`_, _ =`) → unrecoverable inconsistent state on partial failure.
- `db.go:3087–3088` — Default-account swap is non-atomic; the first UPDATE's error is discarded → user can end up with no default account (same pattern in `CreateAccount`/`UpdateAccount`, can yield two defaults).
- `db.go:347–362, 516–522` — Case-insensitive username/email uniqueness is check-then-act with case-sensitive constraints; concurrent signups or `Bob`/`bob` create duplicates; login's `LOWER() … LIMIT 1` becomes nondeterministic.
- `db.go:307–316` — All migration errors swallowed; e.g. the email-unique index silently fails if duplicates exist and uniqueness stays unenforced forever.
- `db.go:879–884 vs 4772` — Mixed timestamp handling: some queries bind `time.Time`, others compare against RFC3339 strings; month-boundary rows can be silently missed and behavior differs between the libsql and SQLite drivers.
- `handlers.go:624, 683, 1348, 1407, 1570, 1663, 1775, 1937, 2454…` — Malformed `date` fields are silently replaced with "today" instead of 400; client believes its date was stored. `ParseMultipartForm` errors also discarded everywhere.
- `handlers.go:301–306` — `renderTemplate` writes directly to the ResponseWriter, so a mid-render error produces a corrupt half-rendered page followed by an error string. Render to a buffer first.
- `db.go` — `rows.Err()` is checked in only one place; mid-iteration connection errors silently truncate result sets (partial data returned as complete).

**Performance**
- `db.go:3977–4004` — `GetSplits` does N+1 queries per split *and* per participant.
- `db.go:1112, 3291, 917, 902` — Reports load the user's *entire* transactions table and aggregate in Go (no SQL date filter).
- `db.go:4583–4888` — `GetNetWorthOverview` runs ~12+ sequential queries *plus a write* (snapshot insert) on a read path; `GetAccountByID` runs full `GetAccounts` (5 queries) for one row; `ensureDefault*` runs on every accounts/categories read.

## 🟡 Low

- `handlers.go:774, 1018, 2633, 2746…` — Internal error strings (`err.Error()`) returned verbatim to clients (driver details, provider error bodies).
- `handlers.go:513–517, 558–563` — Raw session token returned in login/signup JSON body (increases XSS blast radius).
- `handlers.go:89–98` — `Secure` cookie flag depends on client-spoofable `X-Forwarded-Proto`; make it a config flag. No `__Host-` cookie prefix.
- `db.go:293–300` — User AI API keys stored plaintext in SQLite; masked in the API, but a DB copy yields live credentials.
- `db.go:338` — Password policy is only "≥ 6 chars".
- `handlers.go:183, 3136` — Uploads dir `0755`, files `0644` — financial docs world-readable on multi-user hosts; use `0700`/`0600`.
- `handlers.go:3143–3148` — Receipt scan with no file creates a record pointing at an asset `HandleReceiptFile` can never serve → broken link.
- `ai.go:217–219, 384–387, 492–495` — Provider error bodies read unbounded into logs/errors (contrast `assistant_llm.go`'s 4 MiB cap + snippet).
- `assistant.go:73–82` — User-controlled model string reaches the Gemini URL path unvalidated; whitelist model names.
- `handlers.go:817, 998, 1027, 2133` — Several read endpoints have no HTTP method check.
- `handlers.go:797, 2239, 2355…` — `parseMoney` errors silently become 0 for forecast settings; percentages unvalidated for range.
- Dockerfile runs as **root** — add `USER nonroot`. No CI pipeline (`.github/workflows` missing) — add build/test/lint/vulncheck.
- Dependencies stale: `golang.org/x/crypto` v0.26.0 (latest v0.59.0), `x/net` v0.21.0, `websocket` v1.8.12, `antlr` v4.13.0. No known-exploitable path was found (only `bcrypt` is used from `x/crypto`), but upgrade and add `govulncheck` to CI.

## Top priorities

1. **H1** — Replace wildcard extension CORS with explicit extension IDs.
2. **H2** — Add `username` scoping to the `DeleteSplit` participant delete.
3. **H3** — Make money mutations atomic (`SET x = x - ? WHERE x >= ?`) within the existing transactions.
4. **H4/H5** — Global `http.MaxBytesReader` middleware + full `http.Server` timeouts in `main.go`.
5. Rate-limit `/api/ai/parse`, `/quick-save`, `/test-key`; move the Gemini key to a header.
