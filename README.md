# Spendly — local personal finance and budgeting

Spendly tracks transactions, wallets, budgets, bills, goals, debts, receipts and forecasts. Reports and exports are generated on the Spendly host. The app uses SQLite and serves its own styles, scripts and images. It does not need cloud API keys or internet access at runtime.

## Run locally

With Go 1.26 or newer, build and run:

```sh
go build -o spendly .
./spendly
```

Open [http://localhost:8080](http://localhost:8080). A first build may need internet access to cache Go modules. Copy the built binary to an offline machine of the same OS and architecture to run without downloading anything. `PORT` changes the port. For single-device use, restrict access to the listening port with your firewall; don't expose it directly to the public internet.

### Data and migration

- `SPENDLY_DB_PATH` defaults to `spendly.db` in the working directory. Set it to a local file path to use a different database. Keep the working directory writable for `uploads/receipts`.
- Existing local SQLite data is reused. Before upgrading or moving hosts, stop Spendly and back up its SQLite database (including any `-wal`/`-shm` files that remain) and `uploads/` together.
- Cloud databases are unsupported. To keep data from one, export it to a compatible SQLite file first and set `SPENDLY_DB_PATH`. Spendly does not fetch or migrate cloud data. Deprecated `TURSO_DATABASE_URL` is only checked to prevent accidentally starting on an empty database.
- Old local databases may still contain a legacy `ai_settings` table with previously saved keys. Spendly no longer reads or writes it. Revoke obsolete keys at their issuers and consider their presence when handling older backups.
- Receipt images and PDFs are stored locally. Enter receipt details manually before recording an expense. The app no longer downloads OCR or PDF rendering libraries; PDFs open as attachments.

## Local assistant

The English rule-based assistant can draft a transaction from a phrase such as “I spent 3500 on lunch today” and answer “How much did I spend this month?” It is not a general-purpose chatbot. Review the draft and tap **Confirm** to post it. Saved notes remain editable but don't personalize local replies.

## Development

```sh
go test ./...
go vet ./...
```

After changing Tailwind classes, run `bash scripts/build-css.sh`. The stylesheet is embedded; the build script downloads a pinned, checksum-verified CSS compiler on first use only.

For a LAN deployment, use a trusted HTTPS reverse proxy. Configure `TRUSTED_PROXY_CIDRS` only for proxies you control, and have the proxy overwrite client forwarding headers. The browser and app communicate with the same Spendly origin by default.
