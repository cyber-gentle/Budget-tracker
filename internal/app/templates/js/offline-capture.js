// This script is embedded into the public offline shell. Financial drafts and
// a wallet picker snapshot live only in an opt-in IndexedDB store, never CacheStorage.
(() => {
    'use strict';
    const limit = 100;
    const key = 'capture';
    const $ = id => document.getElementById(id);
    const form = $('offline-entry-form');
    const fields = form.elements;
    let db, state, mode = 'checking', busy = false;

    function openStorage() {
        return new Promise((resolve, reject) => {
            const request = indexedDB.open('spendly-offline', 1);
            request.onupgradeneeded = () => request.result.createObjectStore('device');
            request.onsuccess = () => resolve(request.result);
            request.onerror = () => reject(request.error);
            request.onblocked = () => reject(new Error('Close other Spendly tabs and try again.'));
        });
    }

    // A read-modify-write in one IndexedDB transaction prevents two tabs from
    // overwriting one another's drafts. Resolve only after the write commits.
    function device(update) {
        return new Promise((resolve, reject) => {
            const tx = db.transaction('device', update ? 'readwrite' : 'readonly');
            const store = tx.objectStore('device');
            const req = store.get(key);
            let result, problem;
            req.onsuccess = () => {
                try {
                    result = update ? update(req.result) : req.result;
                    if (update) result ? store.put(result, key) : store.delete(key);
                } catch (err) { problem = err; tx.abort(); }
            };
            tx.oncomplete = () => resolve(result);
            tx.onabort = () => reject(problem || tx.error || new Error('Browser storage could not save the change.'));
        });
    }

    function message(text, isError = false) {
        const el = $('notice');
        el.textContent = text;
        el.hidden = !text;
        el.classList.toggle('error', isError);
    }

    async function api(path, payload) {
        const control = new AbortController();
        const timeout = setTimeout(() => control.abort(), 8000);
        try {
            let response;
            try {
                response = await fetch(path, {
                    cache: 'no-store', credentials: 'same-origin', redirect: 'error', signal: control.signal,
                    method: payload === undefined ? 'GET' : 'POST',
                    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                    body: payload === undefined ? undefined : JSON.stringify(payload),
                });
            } catch (_) {
                throw Object.assign(new Error('Could not reach Spendly. Check your connection and try again.'), { network: true });
            }
            const data = await response.json().catch(() => ({}));
            if (!response.ok) throw Object.assign(new Error(data.error || 'Spendly could not complete the request.'), { status: response.status });
            return data;
        } finally { clearTimeout(timeout); }
    }

    function today() {
        const d = new Date();
        return [d.getFullYear(), d.getMonth() + 1, d.getDate()].map(n => String(n).padStart(2, '0')).join('-');
    }

    function minorUnits(value) {
        const match = /^(\d{1,13})(?:[.,](\d{1,2}))?$/.exec(value.trim());
        if (!match) return 0;
        return Number(match[1]) * 100 + Number((match[2] || '').padEnd(2, '0'));
    }

    function render() {
        const enabled = !!state?.profile;
        const access = enabled && (mode === 'online' || mode === 'offline');
        const signedIn = ['online','not-enabled'].includes(mode);
        const pending = access ? state.entries : [];
        const labels = {
            checking: 'Checking this device…',
            online: 'Online · offline entry is enabled',
            offline: 'No internet connection · entries stay on this device',
            'not-enabled': 'Online · set up offline entry before you go',
            signedout: 'Sign in to manage offline entries or sync.',
            mismatch: 'Offline entries are set up for a different account. Sign back in to that account to sync them.',
            blocked: 'Spendly can’t check your account right now.',
            unsupported: 'Offline entry isn’t available in this browser.',
        };
        $('connection').textContent = labels[mode];
        $('setup').hidden = enabled || mode === 'unsupported';
        $('enable').disabled = !signedIn || busy;
        $('capture').hidden = !access;
        $('outbox').hidden = !access;
        $('device-controls').hidden = !enabled;
        $('clear').disabled = busy;
        $('pending-title').textContent = pending.length ? `Pending entries (${pending.length})` : 'Pending entries';
        $('pending-help').textContent = pending.length
            ? 'Only confirmed syncs are removed from this list. Entries won’t count toward balances until they sync.'
            : 'Nothing waiting to sync.';
        $('sync').disabled = mode !== 'online' || !pending.length || busy;
        const walletSelect = fields.namedItem('wallet');
        const selected = walletSelect.value;
        walletSelect.replaceChildren(...(access ? state.wallets : []).map(w => new Option(`${w.name} · ${w.currency}`, String(w.id))));
        if (access && state.wallets.some(w => String(w.id) === selected)) walletSelect.value = selected;
        for (const field of form.elements) field.disabled = !access || busy || !state.wallets.length;
        const list = $('entries');
        list.replaceChildren();
        for (const draft of pending) {
            const item = document.createElement('li');
            item.className = 'entry row';
            const info = document.createElement('div');
            const title = document.createElement('strong');
            const detail = document.createElement('p');
            const amount = (draft.amount_minor / 100).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 });
            title.textContent = `${draft.type === 'expense' ? 'Expense' : 'Income'} · ${draft.currency} ${amount}`;
            detail.textContent = [draft.date, draft.wallet_name, draft.note].filter(Boolean).join(' · ');
            detail.className = 'muted';
            info.append(title, detail);
            if (draft.problem) {
                const error = document.createElement('p');
                error.className = 'muted error';
                error.textContent = draft.problem;
                info.appendChild(error);
            }
            const discard = document.createElement('button');
            discard.type = 'button';
            discard.textContent = 'Discard';
            discard.disabled = busy;
            discard.addEventListener('click', () => run(async () => {
                if (!confirm(draft.attempted ? 'Discard this copy? If it already synced, this will not delete the posted transaction.' : 'Discard this unsynced draft?')) return;
                state = await change(device => { device.entries = device.entries.filter(e => e.id !== draft.id); });
                message('Draft discarded on this device.');
            }));
            item.append(info, discard);
            list.appendChild(item);
        }
    }

    function change(update) {
        const profile = state.profile;
        return device(current => {
            if (!current || current.profile !== profile) throw new Error('Offline settings changed in another tab. Reload this screen.');
            update(current);
            return current;
        });
    }

    async function refresh() {
        state = await device();
        if (navigator.onLine === false) { mode = 'offline'; return; }
        try {
            const info = await api('/api/offline/profile');
            if (!state) { mode = 'not-enabled'; return; }
            if (!info.profile || state.profile !== info.profile) { mode = 'mismatch'; return; }
            state = await change(current => { current.wallets = info.wallets; });
            mode = 'online';
        } catch (err) {
            mode = err.network ? 'offline' : err.status === 401 ? 'signedout' : 'blocked';
        }
    }

    async function run(work) {
        if (busy || !db) return;
        busy = true;
        message('');
        render();
        try { await work(); }
        catch (err) { message(err.message || 'Could not save the change on this device.', true); }
        finally { busy = false; render(); }
    }

    async function ensureShell() {
        await navigator.serviceWorker.register('/sw.js');
        // A first install or upgrade may still be populating the new cache.
        for (let i = 0; i < 20; i++) {
            const saved = await caches.match('/offline');
            if (saved && (await saved.text()).includes('id="offline-entry-form"')) return;
            await new Promise(resolve => setTimeout(resolve, 250));
        }
        throw new Error('The offline page is not ready yet. Stay online and try again.');
    }

    $('enable').addEventListener('click', () => run(async () => {
        await ensureShell();
        const info = await api('/api/offline/profile', {});
        if (!info.profile || !info.wallets?.length) throw new Error('Create a wallet before enabling offline entry.');
        state = await device(current => {
            if (current && current.profile !== info.profile) throw new Error('Another account is already set up on this device.');
            return { profile: info.profile, wallets: info.wallets, entries: current?.entries || [] };
        });
        mode = 'online';
        navigator.storage?.persist?.().catch(() => {});
        message('Offline entry is ready on this device.');
    }));

    form.addEventListener('submit', event => {
        event.preventDefault();
        // Read the controls before run() disables and re-renders them.
        const amount = minorUnits(fields.namedItem('amount').value);
        const walletID = Number(fields.namedItem('wallet').value);
        const type = fields.namedItem('type').value;
        const date = fields.namedItem('date').value;
        const note = fields.namedItem('note').value.trim();
        run(async () => {
            if (!['online', 'offline'].includes(mode)) return;
            if (!Number.isSafeInteger(amount) || amount <= 0 || amount > 100000000000000) {
                throw new Error('Enter an amount greater than zero, with up to two decimal places and no thousands separators.');
            }
            const wallet = state.wallets.find(w => w.id === walletID);
            if (!wallet || !date) throw new Error('Choose a wallet and date.');
            const id = crypto.randomUUID();
            state = await change(current => {
                if (current.entries.length >= limit) throw new Error('There are already 100 drafts. Sync or discard one first.');
                if (!current.wallets.some(w => w.id === wallet.id && w.currency === wallet.currency)) throw new Error('This wallet changed. Select a wallet again.');
                current.entries.push({ id, wallet: wallet.id, wallet_name: wallet.name, currency: wallet.currency, amount_minor: amount, type, date, note });
            });
            fields.namedItem('amount').value = '';
            fields.namedItem('note').value = '';
            message('Saved on this device. This entry hasn’t been posted to your ledger yet.');
        });
    });

    $('sync').addEventListener('click', () => run(async () => {
        await refresh();
        if (mode !== 'online') throw new Error('Sign in to the original account and reconnect to sync.');
        let synced = 0;
        for (const entry of Array.from(state.entries)) {
            let present = false;
            state = await change(current => {
                const found = current.entries.find(e => e.id === entry.id);
                if (found) { found.attempted = true; present = true; }
            });
            if (!present) continue;
            const { id, wallet, currency, amount_minor, type, date, note } = entry;
            try {
                const result = await api('/api/offline/sync', { profile: state.profile, id, wallet, currency, amount_minor, type, date, note });
                if (result.status !== 'synced' || result.id !== id) throw new Error('Spendly didn’t confirm this entry. You can retry safely.');
                state = await change(current => { current.entries = current.entries.filter(e => e.id !== id); });
                synced++;
            } catch (err) {
                state = await change(current => {
                    const found = current.entries.find(e => e.id === id);
                    if (found) found.problem = err.message;
                });
                if (err.status === 401) mode = 'signedout';
                if (err.status === 403) mode = 'mismatch';
                if (err.network) mode = 'offline';
                if (err.status === 409 || err.status === 400) continue;
                message(`${synced ? `${synced} synced. ` : ''}${err.message} Unconfirmed entries are still on this device.`, true);
                return;
            }
        }
        message(state.entries.length ? `${synced} synced. ${state.entries.length} need review.` : `${synced} ${synced === 1 ? 'entry' : 'entries'} synced.`, !!state.entries.length);
    }));

    $('clear').addEventListener('click', () => run(async () => {
        if (!confirm('Turn off offline entry and clear all drafts on this device? Transactions already synced will not be deleted.')) return;
        const profile = state.profile;
        state = await device(current => {
            if (current && current.profile !== profile) throw new Error('Offline settings changed in another tab. Reload this screen.');
            return undefined;
        });
        await refresh();
        message('Offline data cleared from this device.');
    }));

    window.addEventListener('online', () => run(refresh));
    window.addEventListener('offline', () => run(refresh));
    window.addEventListener('pageshow', event => { if (event.persisted) run(refresh); });
    fields.namedItem('date').value = today();
    (async () => {
        if (!window.isSecureContext || !('serviceWorker' in navigator) || !window.indexedDB || !crypto.randomUUID || !window.caches) {
            mode = 'unsupported'; render(); return;
        }
        try { db = await openStorage(); await refresh(); }
        catch (_) { mode = 'unsupported'; }
        render();
    })();
})();
