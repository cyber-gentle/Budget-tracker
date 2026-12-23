// Pop-up messages and the header bell. Loaded by the shared header, so every
// signed-in page has both.

// ─── Pop-up messages ─────────────────────────────────────────────────────────
// type: 'success' (default), 'error', 'info' or 'warning'.
function showToast(msg, type) {
    const kind = ['error', 'info', 'warning'].includes(type) ? type : 'success';
    const LOOK = {
        success: ['bg-emerald-700', '<path d="M20 6 9 17l-5-5"/>'],
        error: ['bg-rose-700', '<path d="M18 6 6 18M6 6l12 12"/>'],
        info: ['bg-slate-600', '<path d="M12 11v6M12 7h.01"/>'],
        warning: ['bg-amber-700', '<path d="M12 6v7M12 17h.01"/>'],
    };
    let box = document.getElementById('toast-container');
    if (!box) {
        box = document.createElement('div');
        box.id = 'toast-container';
        box.className = 'fixed top-[4.5rem] inset-x-3 z-[70] pointer-events-none flex flex-col items-center gap-2';
        document.body.appendChild(box);
    }
    const text = String(msg || 'Something went wrong. Please try again.');
    // The same message twice in a row replaces itself; only the last three stay.
    for (const t of [...box.children]) if (t.dataset.text === text) t.remove();
    while (box.children.length > 2) box.firstElementChild.remove();

    const toast = document.createElement('div');
    toast.dataset.text = text;
    toast.setAttribute('role', kind === 'error' ? 'alert' : 'status');
    toast.className = 'toast-animate pointer-events-auto w-full max-w-sm flex items-center gap-3 p-3 rounded-2xl shadow-xl border bg-white dark:bg-slate-900 border-slate-200 dark:border-slate-700 text-sm font-medium text-slate-900 dark:text-white';
    toast.innerHTML = `<span class="w-8 h-8 shrink-0 rounded-full flex items-center justify-center text-white ${LOOK[kind][0]}"><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${LOOK[kind][1]}</svg></span>
        <span class="flex-1 min-w-0 break-words"></span>
        <button type="button" aria-label="Close message" class="tap-target shrink-0 p-1 rounded-lg text-slate-500 dark:text-slate-400 hover:text-slate-900 dark:hover:text-white cursor-pointer"><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><path d="M18 6 6 18M6 6l12 12"/></svg></button>`;
    toast.children[1].textContent = text;
    toast.querySelector('button').addEventListener('click', () => toast.remove());
    box.appendChild(toast);

    // Problems stay longer: they usually ask the reader to do something.
    setTimeout(() => {
        toast.style.transition = 'opacity 0.3s ease';
        toast.style.opacity = '0';
        setTimeout(() => toast.remove(), 300);
    }, kind === 'success' ? 3500 : 6500);

    // Something was saved, so what needs attention may have changed.
    if (kind === 'success') document.dispatchEvent(new Event('spendly:saved'));
}

// ─── Bell ────────────────────────────────────────────────────────────────────
(function () {
    const bell = document.getElementById('btn-bell');
    const panel = document.getElementById('bell-panel');
    const list = document.getElementById('bell-list');
    const badge = document.getElementById('bell-count');
    if (!bell || !panel) return;

    const ICONS = {
        bill: '<rect x="3" y="4" width="18" height="18" rx="2"/><path d="M16 2v4M8 2v4M3 10h18"/>',
        debt: '<circle cx="9" cy="8" r="4"/><path d="M2 21a7 7 0 0 1 14 0M17 4a4 4 0 0 1 0 8M22 21a7 7 0 0 0-4-6.3"/>',
        budget: '<path d="M21 12A9 9 0 1 1 12 3v9z"/><path d="M16 3.5A9 9 0 0 1 20.5 8H16z"/>',
        balance: '<path d="M3 7l6 6 4-4 8 8M21 11v6h-6"/>',
    };
    const isOpen = () => !panel.classList.contains('hidden');
    let items = null, failed = false, fresh = new Set(), storeKey = '', latest = 0;

    // Which ones this person has already looked at, kept in this browser.
    function seen() {
        try { return new Set(JSON.parse(localStorage.getItem(storeKey) || '[]')); } catch (e) { return new Set(); }
    }
    function markSeen() {
        if (!items) return;
        for (const n of items) if (!seen().has(n.id)) fresh.add(n.id);
        try { localStorage.setItem(storeKey, JSON.stringify(items.map(n => n.id))); } catch (e) {}
        drawBadge();
    }
    function drawBadge() {
        const old = seen();
        const count = (items || []).filter(n => !old.has(n.id)).length;
        badge.textContent = count > 9 ? '9+' : count;
        badge.classList.toggle('hidden', count === 0);
        bell.setAttribute('aria-label', count ? `Notifications, ${count} new` : 'Notifications');
    }
    function message(title, text) {
        list.innerHTML = '<div class="px-6 py-10 text-center"><p class="text-sm font-semibold text-slate-900 dark:text-white"></p><p class="text-sm text-slate-500 dark:text-slate-400 mt-1"></p></div>';
        list.querySelectorAll('p')[0].textContent = title;
        list.querySelectorAll('p')[1].textContent = text;
    }
    function draw() {
        if (failed) return message('Could not load your notifications', 'Check your internet, then open this again.');
        if (!items) return message('Loading…', '');
        if (!items.length) return message('You are all caught up', 'Bills, debts and budgets that need you will show here.');
        let hide = false;
        try { hide = localStorage.getItem('spendly_hide_balance') === 'true'; } catch (e) {}
        list.replaceChildren(...items.map(n => {
            const urgent = n.level === 'urgent';
            const row = document.createElement('a');
            row.href = n.link;
            row.className = 'flex items-center gap-3 px-4 py-3 hover:bg-slate-50 dark:hover:bg-slate-800 transition-colors';
            row.innerHTML = `<span class="w-10 h-10 shrink-0 rounded-full flex items-center justify-center ${urgent ? 'bg-rose-50 dark:bg-rose-950 text-rose-700 dark:text-rose-300' : 'bg-emerald-50 dark:bg-emerald-950 text-emerald-700 dark:text-emerald-300'}"><svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${ICONS[n.kind] || ICONS.bill}</svg></span>
                <span class="flex-1 min-w-0"><span class="block text-sm font-semibold text-slate-900 dark:text-white break-words"></span><span class="block text-xs mt-0.5 ${urgent ? 'text-rose-700 dark:text-rose-300 font-medium' : 'text-slate-500 dark:text-slate-400'}"></span></span>
                <span class="text-sm font-bold whitespace-nowrap text-slate-900 dark:text-white"></span>
                <span class="w-2 h-2 shrink-0 rounded-full ${fresh.has(n.id) ? 'bg-emerald-600 dark:bg-emerald-400' : ''}">${fresh.has(n.id) ? '<span class="sr-only">New</span>' : ''}</span>`;
            row.children[1].children[0].textContent = n.title;
            row.children[1].children[1].textContent = n.detail;
            row.children[2].textContent = n.amount ? (hide ? '••••' : n.amount) : '';
            return row;
        }));
    }
    async function load() {
        const mine = ++latest;
        try {
            const res = await fetch('/api/notifications');
            if (!res.ok) throw new Error('status ' + res.status);
            const data = await res.json();
            if (mine !== latest) return;
            storeKey = 'spendly-seen:' + data.username;
            items = data.notifications || [];
            failed = false;
        } catch (e) {
            if (mine !== latest) return;
            failed = !items;
        }
        if (isOpen()) { markSeen(); draw(); } else drawBadge();
    }
    function close() {
        panel.classList.add('hidden');
        bell.setAttribute('aria-expanded', 'false');
        fresh.clear();
    }
    bell.addEventListener('click', () => {
        if (isOpen()) return close();
        panel.classList.remove('hidden');
        bell.setAttribute('aria-expanded', 'true');
        markSeen();
        draw();
        load();
    });
    // Capture phase: some header buttons stop their clicks from bubbling.
    document.addEventListener('click', e => {
        if (isOpen() && !panel.contains(e.target) && !bell.contains(e.target)) close();
    }, true);
    document.addEventListener('keydown', e => {
        if (e.key === 'Escape' && isOpen()) { close(); bell.focus(); }
    });
    let wait;
    document.addEventListener('spendly:saved', () => { clearTimeout(wait); wait = setTimeout(load, 600); });
    // After the page's own data, which matters more.
    if (document.readyState === 'complete') load(); else window.addEventListener('load', load);
})();
