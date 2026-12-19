# Spendly — local personal finance and budgeting

Spendly tracks transactions, wallets, budgets, bills, goals, debts, receipts and forecasts. Reports and exports are generated on the Spendly host. The app uses SQLite and serves its own styles, scripts and images. It does not need cloud API keys or internet access at runtime.

## Run locally

With Go 1.26 or newer, build and run:

```sh
go build -o spendly .
./spendly
```

Open [http://localhost:8080](http://localhost:8080). A first build may need internet access to cache Go modules. Copy the built binary to an offline machine of the same OS and architecture to run without downloading anything. `PORT` changes the port. The default bind address is `127.0.0.1`; change `SPENDLY_HOST` only for deliberate LAN or proxy access. For Docker use `-p 127.0.0.1:8080:8080` for local-only access.

### Data and migration

- `SPENDLY_DB_PATH` defaults to `spendly.db` in the working directory. Set it to a local file path to use a different database. Keep the working directory writable for `uploads/receipts`.
- Existing local SQLite data is reused. Before upgrading or moving hosts, stop Spendly and back up its SQLite database (including any `-wal`/`-shm` files that remain) and `uploads/` together.
- Cloud databases are unsupported. To keep data from one, export it to a compatible SQLite file first and set `SPENDLY_DB_PATH`. Spendly does not fetch or migrate cloud data. Deprecated `TURSO_DATABASE_URL` is only checked to prevent accidentally starting on an empty database.
- Old local databases may still contain a legacy `ai_settings` table with previously saved keys. Spendly no longer reads or writes it. Revoke obsolete keys at their issuers and consider their presence when handling older backups.
- Receipt images and PDFs are stored locally. Enter receipt details manually before recording an expense. The app no longer downloads OCR or PDF rendering libraries; PDFs open as attachments.

### Dashboard numbers

Wallet balances include opening balances and recorded transfers and are shown separately by currency. Dashboard cash flow, spending breakdown, monthly budgets, and the assistant’s monthly spending answer use the profile currency only. Amounts in other currencies are not converted or included in those totals. If you change your profile currency, review your budget limits: existing numeric limits are not converted. The separate Reports and transaction export views are not part of this dashboard calculation.

## Local assistant

The English rule-based assistant can draft a transaction from a phrase such as “I spent 3500 on lunch today” and answer “How much did I spend this month?” It is not a general-purpose chatbot. Review the draft and tap **Confirm** to post it. Saved notes remain editable but don't personalize local replies.

### Optional offline voice

On the machine running Spendly, install FFmpeg, the `whisper-cli` executable from **whisper.cpp**, and **Piper** (`piper-tts`; the Python CLI may also require `pathvalidate`). Provision a local English whisper.cpp model (for example `ggml-tiny.en.bin`) and an English Piper voice (`.onnx` and its matching `.onnx.json` side by side). Obtain the engines and models once from their official distributions, or transfer them to an offline machine. They are not bundled or fetched by Spendly.

Set absolute paths and restart Spendly:

```sh
export SPENDLY_FFMPEG_BIN=/usr/bin/ffmpeg
export SPENDLY_WHISPER_BIN=/opt/voice/whisper-cli
export SPENDLY_WHISPER_MODEL=/opt/voice/ggml-tiny.en.bin
export SPENDLY_PIPER_BIN=/opt/voice/.venv/bin/piper
export SPENDLY_PIPER_MODEL=/opt/voice/en_US-lessac-low.onnx
./spendly
```

- Open the assistant. Tap the microphone, speak in English, and tap Stop (recording also stops after 15 seconds). Review or edit the transcript before pressing **Send**. Use digits for any amount the transcript spells out. Then review and confirm any draft separately.
- Enable **Read replies aloud on this device** from the assistant's settings. If autoplay is blocked, use the Play control. Spoken replies and transcription are configured independently. Typing works with no voice engines.
- Microphone capture requires a compatible browser on `localhost` or HTTPS and explicit browser permission. The browser sends audio only to the Spendly origin, which is the local machine for a localhost install. Raw recordings and spoken replies aren't stored in the database; per-request temporary files are removed on completion. The app does not use browser speech-recognition or synthesis services.
- For offline use, run on a workstation or a private LAN host. The hosted read-only demo isn't an offline install and does not process microphone audio.

## Development

```sh
go test ./...
go vet ./...
```

After changing Tailwind classes, run `bash scripts/build-css.sh`. The stylesheet is embedded; the build script downloads a pinned, checksum-verified CSS compiler on first use only.

For a LAN deployment, use a trusted HTTPS reverse proxy. Configure `TRUSTED_PROXY_CIDRS` only for proxies you control, and have the proxy overwrite client forwarding headers. The browser and app communicate with the same Spendly origin by default.
