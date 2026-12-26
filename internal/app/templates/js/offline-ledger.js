// IndexedDB holds a ledger snapshot and an outbox, never a session token.
// The service worker caches only public templates and design assets.
(() => {
    'use strict';
    const offlineShell = !!document.querySelector('meta[name="spendly-offline-shell"]');
    if (!window.isSecureContext || !window.indexedDB || !window.crypto?.randomUUID) { if (offlineShell) location.replace('/offline'); return; }
    const shell = offlineShell;
    if (shell && location.pathname.startsWith('/offline-shell/')) { location.replace(location.pathname.endsWith('/transactions') ? '/transactions' : '/dashboard'); return; }
    let verified = document.querySelector('meta[name="spendly-ledger-account"]')?.content;
    const ledgerPage = shell || ['/dashboard', '/transactions'].includes(location.pathname);
    const fetchRaw = window.fetch.bind(window);
    async function network(input, init) {
        const response = await fetchRaw(input,init);
        if (response.ok && input === '/api/user/delete' && init?.method === 'POST') {
            const account = get(activeKey);
            await lock().catch(() => {});
            await record(account,() => undefined).catch(() => {});
        }
        return response;
    }
    const activeKey = 'spendly-ledger-account';
    const disabledKey = 'spendly-ledger-disabled';
    const epochKey = 'spendly-ledger-epoch';
    const get = key => { try { return localStorage.getItem(key); } catch (_) { return null; } };
    const set = (key, value) => { try { localStorage.setItem(key, value); } catch (_) {} };
    const nowISO = () => {
        const d = new Date();
        return [d.getFullYear(), d.getMonth() + 1, d.getDate()].map(n => String(n).padStart(2, '0')).join('-');
    };
    const disabled = () => get(disabledKey) === 'yes';
    let dbPromise, working = false, paused = false, timer, lastRun = 0;
    const reads = new Set(['/api/accounts','/api/transactions','/api/categories','/api/tags','/api/analytics','/api/budgets/smart']);

    function db() {
        if (!dbPromise) dbPromise = new Promise((resolve, reject) => {
            const open = indexedDB.open('spendly-ledger', 1);
            open.onupgradeneeded = () => open.result.createObjectStore('ledger');
            open.onsuccess = () => resolve(open.result);
            open.onerror = () => reject(open.error);
            open.onblocked = () => reject(new Error('Device storage is busy.'));
        });
        return dbPromise;
    }
    async function record(account, edit) {
        if (!account) return;
        const storage = await db();
        return new Promise((resolve, reject) => {
            const tx = storage.transaction('ledger', edit ? 'readwrite' : 'readonly');
            const store = tx.objectStore('ledger');
            const req = store.get(account);
            let value, failure;
            req.onsuccess = () => {
                try {
                    value = edit ? edit(req.result) : req.result;
                    if (edit) value ? store.put(value, account) : store.delete(account);
                } catch (err) { failure = err; tx.abort(); }
            };
            tx.oncomplete = () => resolve(value);
            tx.onabort = () => reject(failure || tx.error || new Error('Device storage could not save the change.'));
        });
    }
    const available = () => {
        const account = get(activeKey);
        return !disabled() && account && (shell || account === verified) ? account : '';
    };
    const current = () => record(available());
    const json = (data, status = 200) => new Response(JSON.stringify(data), {status, headers:{'Content-Type':'application/json'}});
    function message(text) {
        const status = document.getElementById('offline-ledger-status');
        if (!status) return;
        status.textContent = text;
        status.hidden = !text;
    }
    function describe(local) {
        const pending = local?.queue.length || 0;
        const conflicts = local?.queue.filter(e => e.problem).length || 0;
        review(local);
        message([navigator.onLine === false || paused ? 'Offline' : '', pending ? `${pending} pending` : '', conflicts ? `${conflicts} need review in Transactions` : ''].filter(Boolean).join(' · '));
    }
    function review(local) {
        const list = document.getElementById('offline-ledger-review');
        if (!list) return;
        list.replaceChildren();
        for (const entry of local?.queue || []) {
            if (!entry.problem) continue;
            const item = document.createElement('li');
            const text = document.createElement('p');
            text.textContent = `${entry.note || entry.date || 'Pending change'}: ${entry.problem}`;
            const discard = document.createElement('button');
            discard.type = 'button';
            discard.className = 'tap-target text-sm font-semibold';
            discard.textContent = 'Discard device copy';
            discard.onclick = async () => {
                if (!confirm('Discard this unsynced change? This will not change the server transaction.')) return;
                const account = get(activeKey);
                const value = await record(account, stored => {
                    if (get(activeKey) !== account || !stored) return stored;
                    stored.queue = stored.queue.filter(e => e.id !== entry.id || !e.problem);
                    return stored;
                });
                describe(value);
                window.dispatchEvent(new Event('spendly:ledger-updated'));
            };
            item.append(text, discard);
            list.append(item);
        }
        list.hidden = !list.childElementCount;
    }
    function lock() {
        const account = get(activeKey);
        set(epochKey, crypto.randomUUID());
        set(activeKey, '');
        if (!account) return Promise.resolve();
        // Keep unsynced work for the original owner, not the private snapshot.
        return record(account, value => value?.queue.length ? {queue:value.queue, sequence:value.sequence} : undefined);
    }
    document.addEventListener('submit', e => {
        const form = e.target;
        if (form instanceof HTMLFormElement && ['/api/logout','/api/login','/api/signup'].includes(new URL(form.action).pathname)) {
            // Invalidate immediately, even if the network request fails.
            void lock().catch(() => {});
        }
    }, true);
    window.addEventListener('storage', e => {
        if (shell && e.key === activeKey && e.oldValue && e.oldValue !== e.newValue) location.replace('/offline');
    });
    window.spendlyOffline = {
        async toggle() {
            if (disabled()) { set(disabledKey, 'no'); location.reload(); return; }
            const account = get(activeKey);
            try {
                const local = await record(account);
                if (local?.queue.length) {
                    alert('This device still has pending transactions. Let them sync before turning off the offline ledger.');
                    return;
                }
                set(disabledKey, 'yes');
                await lock();
                location.reload();
            } catch (_) { alert('Could not change offline storage on this device.'); }
        },
        disabled,
    };
    document.addEventListener('DOMContentLoaded', () => {
        document.querySelectorAll('[data-spendly-offline-toggle]').forEach(control => {
            control.hidden = false;
            control.textContent = disabled() ? 'Enable offline ledger on this device' : 'Disable offline ledger on this device';
        });
    });
    if (!ledgerPage) { window.fetch = network; return; }

    function walletsFor(local) {
        const wallets = new Map(local.data['/api/accounts'].accounts.map(a => [a.id,{...a}]));
        for (const e of local.queue) {
            if (e.problem || !e.operation?.startsWith('wallet-')) continue;
            if (e.operation === 'wallet-delete') { wallets.delete(e.target); continue; }
            const next = e.wallet_data;
            const id = e.target || e.local_id;
            const old = wallets.get(id);
            const opening = next.opening_minor / 100;
            if (next.default) for (const wallet of wallets.values()) wallet.is_default = false;
            wallets.set(id,{...old, id, name:next.name, type:next.type, currency:next.currency, icon:next.icon, color:next.color,
                initial_balance:opening, current_balance:(old?.current_balance || 0) - (old?.initial_balance || 0) + opening,
                tx_count:old?.tx_count || 0,is_default:next.default || !!old?.is_default,wallet_ref:e.target ? undefined : e.id});
        }
        return [...wallets.values()];
    }
    function fromEntry(e, wallet, id) {
        return {id, account_id:e.wallet, account_name:wallet?.name || '', account_icon:wallet?.icon || '', amount:e.amount_minor / 100,
            date:e.date, type:e.type, category:e.category || 'other', note:e.note, tags:e.tags,
            tag_list:e.tags?.split(',').map(s => s.trim()).filter(Boolean), offline_pending:true};
    }
    function rows(local) {
        const wallets = walletsFor(local);
        const items = new Map(local.data['/api/transactions'].map(row => [row.id,row]));
        for (const e of local.queue) {
            if (e.problem || e.operation === 'transfer' || e.operation?.startsWith('wallet-')) continue;
            const id = e.target || e.local_id;
            if (e.operation === 'delete') items.delete(id);
            else items.set(id, fromEntry(e, wallets.find(a => a.id === e.wallet), id));
        }
        return [...items.values()].sort((a,b) => String(b.date).slice(0,10).localeCompare(String(a.date).slice(0,10)));
    }
    function changes(local) {
        const items = new Map(local.data['/api/transactions'].map(row => [row.id,row]));
        const deltas = [];
        for (const e of local.queue) {
            if (e.problem || e.operation?.startsWith('wallet-')) continue;
            if (e.operation === 'transfer') {
                deltas.push({...e, type:'expense'}, {...e, wallet:e.to_wallet, type:'income'});
                continue;
            }
            const previous = items.get(e.target);
            if (previous) deltas.push({wallet:previous.account_id, date:previous.date, type:previous.type, amount_minor:-Math.round(previous.amount*100)});
            if (e.operation !== 'delete') deltas.push(e);
        }
        return deltas;
    }
    function localRead(local, url) {
        if (url.pathname === '/api/transactions') {
            const n = Number(url.searchParams.get('limit'));
            return json(n > 0 ? rows(local).slice(0,n) : rows(local));
        }
        if (url.pathname.startsWith('/api/transactions/')) {
            const item = rows(local).find(t => t.id === Number(url.pathname.split('/').pop()));
            return item ? json(item) : json({error:'That transaction isn’t on this device.'},404);
        }
        const snapshot = local.data[url.pathname];
        if (!local.queue.length) return json(snapshot);
        const pending = changes(local);
        const delta = (entries, test) => entries.reduce((sum,e) => test(e) ? sum + (e.type === 'income' ? e.amount_minor : -e.amount_minor) : sum, 0) / 100;
        if (url.pathname === '/api/accounts') {
            const accounts = walletsFor(local).map(a => ({...a, current_balance: Math.round((a.current_balance + delta(pending,e => e.wallet === a.id)) * 100)/100}));
            return json({...snapshot, accounts, total_balance:accounts.reduce((sum,a) => sum + a.current_balance,0)});
        }
        if (url.pathname === '/api/analytics') {
            const s = {...snapshot.summary};
            const month = (local.date || nowISO()).slice(0,7);
            const income = delta(pending,e => e.operation !== 'transfer' && e.type === 'income' && e.date.startsWith(month));
            const expense = -delta(pending,e => e.operation !== 'transfer' && e.type === 'expense' && e.date.startsWith(month));
            s.balance += delta(pending,() => true);
            s.this_month_income += income;
            s.this_month_expense += expense;
            s.savings_rate = s.this_month_income > s.this_month_expense ? Math.trunc(100 * (s.this_month_income - s.this_month_expense) / s.this_month_income) : 0;
            return json({...snapshot, summary:s});
        }
        return json(snapshot);
    }
    function minorUnits(value) {
        const m = /^(\d{1,13})(?:\.(\d{1,2}))?$/.exec(value.trim());
        if (!m) return 0;
        return Number(m[1]) * 100 + Number((m[2] || '').padEnd(2,'0'));
    }
    async function queueTransaction(form, account, target = 0) {
        const deleting = !form;
        const amount = minorUnits(String(form?.get('amount') || ''));
        const date = String(form?.get('date') || nowISO());
        const type = String(form?.get('type') || '');
        const note = String(form?.get('note') || '').trim();
        const category = String(form?.get('category') || '').trim();
        const tags = String(form?.get('tags') || '').trim();
        if (!deleting && (amount <= 0 || amount > 100000000000000 || !['income','expense'].includes(type) || !/^\d{4}-\d{2}-\d{2}$/.test(date) || [...note].length > 240 || [...category].length > 100 || [...tags].length > 500)) {
            return json({error:'Check the amount, date, category and note before saving.'},400);
        }
        try {
            const local = await record(account, value => {
                if (!value?.data || disabled() || get(activeKey) !== account) throw new Error('Sign in on this device before recording offline.');
                const edit = target > 0;
                const existing = value.queue.find(e => !e.operation?.startsWith('wallet-') && (target < 0 ? e.local_id === target : edit && e.target === target));
                if (existing?.attempted) throw new Error('This change may already have synced. Reconnect before changing it again.');
                if (target < 0 && !existing) throw new Error('This draft is no longer on this device.');
                if (target < 0 && deleting) { value.queue = value.queue.filter(e => e !== existing); return value; }
                const base = edit && value.data['/api/transactions'].find(t => t.id === target);
                if (edit && !base?.offline_revision) throw new Error('This transaction needs a connection to change.');
                if (!existing && value.queue.length >= 100) throw new Error('There are already 100 pending entries. Reconnect before adding more.');
                const accounts = walletsFor(value);
                const id = Number(form?.get('account_id'));
                const wallet = id ? accounts.find(a => a.id === id) : accounts.find(a => a.is_default) || accounts[0];
                if (!deleting && !wallet) throw new Error('Choose a wallet available on this device.');
                if (!existing) value.sequence = (value.sequence || 0) + 1;
                const operation = deleting ? 'delete' : edit ? 'update' : undefined;
                const item = {id: existing?.id || crypto.randomUUID(), local_id:existing?.local_id || -value.sequence,
                    operation, target: edit ? target : undefined, revision:base?.offline_revision,
                    ...(deleting ? {} : {wallet:wallet.id, wallet_ref:wallet.wallet_ref, currency:wallet.currency || 'NGN', amount_minor:amount, type,date,note,category,tags})};
                if (existing) value.queue[value.queue.indexOf(existing)] = item;
                else value.queue.push(item);
                return value;
            });
            describe(local);
            schedule(350);
            return json({status:'ok', offline_pending:true});
        } catch (err) { return json({error:err.message || 'Could not save on this device.'},503); }
    }
    function currencyKey(value) {
        return {'₦':'NGN','$':'USD','€':'EUR','£':'GBP'}[value] || String(value || 'NGN').trim().toUpperCase();
    }
    async function queueTransfer(body, account) {
        try {
            const amount = minorUnits(String(body.amount || ''));
            const note = String(body.note || '').trim();
            const date = String(body.date || nowISO());
            const from = Number(body.from_account_id), to = Number(body.to_account_id);
            if (!from || !to || from === to || amount <= 0 || amount > 100000000000000 || [...note].length > 240 || !/^\d{4}-\d{2}-\d{2}$/.test(date)) {
                return json({error:'Check the wallets, amount, date and note.'},400);
            }
            const local = await record(account, value => {
                if (!value?.data || disabled() || get(activeKey) !== account) throw new Error('Sign in to the same account to record the transfer.');
                if (value.queue.length >= 100) throw new Error('Reconnect to sync pending entries before recording another transfer.');
                const accounts = walletsFor(value);
                const a = accounts.find(wallet => wallet.id === from), b = accounts.find(wallet => wallet.id === to);
                if (!a || !b || currencyKey(a.currency) !== currencyKey(b.currency)) throw new Error('Offline transfers require two available wallets in the same currency.');
                value.sequence = (value.sequence || 0) + 1;
                value.queue.push({id:crypto.randomUUID(), local_id:-value.sequence, operation:'transfer', wallet:from, wallet_ref:a.wallet_ref, to_wallet:to, to_wallet_ref:b.wallet_ref, currency:currencyKey(a.currency), amount_minor:amount, date,note});
                return value;
            });
            describe(local);
            schedule(350);
            return json({status:'ok', offline_pending:true},201);
        } catch (err) { return json({error:err.message || 'Could not save the transfer on this device.'},503); }
    }
    async function queueWallet(body, account, target = 0) {
        try {
            const deleting = !body;
            const result = await record(account, value => {
                if (!value?.data || disabled() || get(activeKey) !== account) throw new Error('Sign in to the same account to change a wallet.');
                const existing = value.queue.find(e => target < 0 ? e.local_id === target : target > 0 && e.target === target && e.operation?.startsWith('wallet-'));
                if (existing?.attempted) throw new Error('This wallet change might have synced already. Reconnect before changing it again.');
                if (target < 0 && !existing) throw new Error('This wallet is no longer available on this device.');
                const old = target && walletsFor(value).find(a => a.id === target);
                const base = target > 0 && value.data['/api/accounts'].accounts.find(a => a.id === target);
                if (target > 0 && !base?.offline_revision) throw new Error('Reconnect to change this wallet.');
                if (deleting) {
                    if (!old || old.is_default || old.initial_balance !== 0 || old.current_balance !== 0 || old.tx_count > 0 || value.queue.some(e => e.wallet === target || e.to_wallet === target)) {
                        throw new Error('Only empty, non-default wallets can be deleted offline. Reconnect to move this wallet’s balance and history.');
                    }
                    if (target < 0) { value.queue = value.queue.filter(e => e !== existing); return value; }
                }
                if (!existing && value.queue.length >= 100) throw new Error('Reconnect to sync pending changes before adding more.');
                let details;
                if (!deleting) {
                    const name = String(body.name || '').trim();
                    const opening = Number(body.initial_balance ?? 0);
                    if (!name || [...name].length > 100 || !Number.isFinite(opening) || Math.abs(opening) > 1e12) throw new Error('Check the wallet name and opening balance.');
                    details = {name, type:String(body.type || 'bank'), currency:old?.currency || value.data['/api/accounts'].currency || '₦', opening_minor:Math.round(opening * 100),
                        color:/^#[a-f0-9]{6}$/i.test(body.color || '') ? body.color : '#3B82F6', icon:[...String(body.icon || '').replace(/[<>"'&`\\]/g,'')].slice(0,16).join(''), default:!!(body.is_default || old?.is_default)};
                }
                if (!existing) value.sequence = (value.sequence || 0) + 1;
                const e = {id:existing?.id || crypto.randomUUID(), local_id:existing?.local_id || -value.sequence,
                    operation:deleting ? 'wallet-delete' : target > 0 ? 'wallet-update' : 'wallet-create',
                    target:target > 0 ? target : undefined,revision:base?.offline_revision,wallet_data:details,note:old?.name || details?.name};
                if (existing) value.queue[value.queue.indexOf(existing)] = e;
                else value.queue.push(e);
                return value;
            });
            describe(result);
            return json({status:deleting ? 'deleted' : 'ok',offline_pending:true});
        } catch (err) { return json({error:err.message || 'Could not save the wallet on this device.'},409); }
    }
    window.fetch = async (input, init) => {
        if (typeof input !== 'string' || !input.startsWith('/api/') || disabled()) return network(input, init);
        const url = new URL(input, location.origin);
        const method = (init?.method || 'GET').toUpperCase();
        const isRead = method === 'GET' && (reads.has(url.pathname) || /^\/api\/transactions\/-?\d+$/.test(url.pathname));
        const account = available();
        const local = (isRead || method !== 'GET') && account ? await record(account).catch(() => undefined) : undefined;
        if (isRead && local?.data && (shell || paused || local.queue.length || navigator.onLine === false)) return localRead(local,url);
        if (method === 'POST' && url.pathname === '/api/transactions' && init?.body instanceof FormData && local?.data) return queueTransaction(init.body,account);
        if (method === 'POST' && url.pathname === '/api/accounts/transfer' && typeof init?.body === 'string' && local?.data && (shell || paused || navigator.onLine === false)) {
            try { return queueTransfer(JSON.parse(init.body),account); } catch (_) { return json({error:'Invalid transfer.'},400); }
        }
        const walletID = /^\/api\/accounts\/(-?\d+)$/.exec(url.pathname);
        const offlineWallet = local?.data && (shell || paused || navigator.onLine === false || Number(walletID?.[1]) < 0);
        if (offlineWallet) {
            if (walletID && method === 'DELETE') return queueWallet(null,account,Number(walletID[1]));
            if ((walletID && method === 'PUT') || (url.pathname === '/api/accounts' && method === 'POST')) {
                try { return queueWallet(JSON.parse(init.body),account,Number(walletID?.[1] || 0)); }
                catch (_) { return json({error:'Invalid wallet details.'},400); }
            }
        }
        const transactionID = /^\/api\/transactions\/(-?\d+)$/.exec(url.pathname);
        const queuedChange = transactionID && local?.queue.some(e => e.target === Number(transactionID[1]) && ['delete','update'].includes(e.operation));
        if (transactionID && local?.data && (shell || paused || navigator.onLine === false || queuedChange || Number(transactionID[1]) < 0)) {
            if (method === 'DELETE') return queueTransaction(null,account,Number(transactionID[1]));
            if (method === 'PUT' && init?.body instanceof FormData) return queueTransaction(init.body,account,Number(transactionID[1]));
        }
        if (method !== 'GET' && (paused || navigator.onLine === false || Number(transactionID?.[1]) < 0)) return json({error:'This action needs a connection.'},503);
        if (isRead && shell && !local?.data) return json({error:'Sign in online to prepare this device.'},401);
        try {
            const response = await network(input,init);
            if (method !== 'GET' && response.ok) schedule(350);
            return response;
        } catch (err) {
            if (isRead && local?.data && get(activeKey) === account) { paused = true; describe(local); return localRead(local,url); }
            throw err;
        }
    };

    async function request(url, body) {
        const control = new AbortController();
        const stop = setTimeout(() => control.abort(), 8000);
        try {
            const res = await network(url, {method:body ? 'POST' : 'GET', credentials:'same-origin', cache:'no-store', redirect:'error', signal:control.signal,
                headers:{Accept:'application/json','Content-Type':'application/json'}, body:body ? JSON.stringify(body) : undefined});
            const data = await res.json().catch(() => ({}));
            return {status:res.status, ok:res.ok, data};
        } finally { clearTimeout(stop); }
    }
    async function synchronize() {
        if (disabled() || working || navigator.onLine === false) return;
        working = true;
        const epoch = get(epochKey);
        const intact = () => !disabled() && epoch === get(epochKey);
        const previous = get(activeKey);
        try {
            let p = await request('/api/offline/profile');
            if (!intact()) return;
            if (p.status === 401) { await lock(); if (shell) location.replace('/login'); return; }
            if (p.ok && !p.data.profile) p = await request('/api/offline/profile',{});
            const account = p.data.profile;
            if (!p.ok || !account || !intact()) return;
            if (previous && previous !== account) {
                set(activeKey,'');
                await record(previous, value => value?.queue.length ? {queue:value.queue, sequence:value.sequence} : undefined);
                if (shell) { location.reload(); return; }
            }
            let local = await record(account);
            const confirmed = new Set();
            let marked = false;
            for (const entry of local?.queue || []) {
                if (entry.problem || !intact()) continue;
                let ready = false;
                await record(account, value => {
                    const found = value?.queue.find(e => e.id === entry.id);
                    if (found && !found.problem) { found.attempted = true; ready = true; }
                    return value;
                });
                if (!ready || !intact()) continue;
                const {id,wallet,currency,amount_minor,type,date,note,category,tags,operation,target,revision,to_wallet,wallet_ref,to_wallet_ref,wallet_data} = entry;
                const result = await request('/api/offline/sync',{profile:account,id,wallet:wallet_ref ? 0 : wallet,currency,amount_minor,type,date,note,category,tags,operation,target,revision,to_wallet:to_wallet_ref ? 0 : to_wallet,wallet_ref,to_wallet_ref,wallet_data});
                if (!intact()) return;
                if (result.ok && result.data.status === 'synced' && result.data.id === id) confirmed.add(id);
                else if ([400,409].includes(result.status)) await record(account, value => {
                    const found = value?.queue.find(e => e.id === id);
                    if (found) { marked = true; found.problem = result.data.error || 'This entry could not be synced.'; }
                    return value;
                });
                else return; // Don't refresh a snapshot that might already include an unconfirmed write.
            }
            const result = await request('/api/offline/ledger');
            if (!intact() || !result.ok || result.data.profile !== account || !result.data.data) return;
            local = await record(account, value => {
                if (!intact()) return value;
                const queue = (value?.queue || []).filter(e => !confirmed.has(e.id));
                for (const e of queue) {
                    if (e.wallet_ref && result.data.wallet_refs?.[e.wallet_ref]) e.wallet = result.data.wallet_refs[e.wallet_ref];
                    if (e.to_wallet_ref && result.data.wallet_refs?.[e.to_wallet_ref]) e.to_wallet = result.data.wallet_refs[e.to_wallet_ref];
                }
                return {data:result.data.data, date:result.data.date, queue, sequence:value?.sequence || 0};
            });
            if (!intact()) return;
            verified = account;
            set(activeKey,account);
            paused = false;
            describe(local);
            if (shell || confirmed.size || marked || account !== previous) {
                window.dispatchEvent(new Event('spendly:ledger-updated'));
            }
        } catch (_) {
            paused = true;
            describe(await current().catch(() => undefined));
        } finally { working = false; lastRun = Date.now(); }
    }
    function schedule(delay) {
        if (disabled() || navigator.onLine === false) return;
        clearTimeout(timer);
        timer = setTimeout(() => {
            if (navigator.locks?.request) navigator.locks.request('spendly-ledger-sync', {ifAvailable:true}, lock => lock && synchronize()).catch(() => {});
            else void synchronize();
        },delay);
    }
    window.addEventListener('online', () => schedule(0));
    window.addEventListener('offline', () => { paused = true; current().then(describe, () => describe()); });
    window.addEventListener('focus', () => { if (Date.now() - lastRun > 3000) schedule(0); });
    const pageEpoch = get(epochKey);
    window.addEventListener('pageshow', e => {
        if (!e.persisted) return;
        if (get(epochKey) !== pageEpoch) location.reload();
        else schedule(0);
    });
    document.addEventListener('visibilitychange', () => { if (!document.hidden && Date.now() - lastRun > 3000) schedule(0); });
    window.addEventListener('load', () => schedule(0));
    setInterval(() => { if (!document.hidden) current().then(value => { if (paused || value?.queue.some(e => !e.problem)) schedule(0); }, () => {}); },15000);
    document.addEventListener('DOMContentLoaded', () => {
        current().then(value => {
            if (shell && !value?.data) { location.replace('/offline'); return; }
            if (shell) document.documentElement.classList.add('ledger-ready');
            if (shell && navigator.onLine === false) paused = true;
            describe(value);
        }, () => { if (shell) location.replace('/offline'); });
    });
})();
