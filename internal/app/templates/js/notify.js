// Pop-up messages. Loaded by the shared header, so every signed-in page has them.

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
}
