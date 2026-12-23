// Budgets page: this month's limits, the "Set limits" form and suggested limits.
// Uses the page's fmtMoney, esc and currentCurrency, and showToast from notify.js.
(function initBudgets() {
    const $ = id => document.getElementById(id);
    if (!$('budgets-list')) return;

    let report = null;
    let limits = {}; // category -> monthly limit, as saved

    const PILLS = {
        exceeded: 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-400',
        warning: 'bg-amber-50 dark:bg-amber-950/60 text-amber-700 dark:text-amber-400',
        caution: 'bg-amber-50 dark:bg-amber-950/60 text-amber-700 dark:text-amber-400',
        ok: 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-400',
    };
    const BARS = { exceeded: 'bg-rose-500', warning: 'bg-amber-500', caution: 'bg-amber-500', ok: 'bg-emerald-500' };

    window.loadBudgets = async function loadBudgets() {
        try {
            const res = await fetch('/api/budgets/smart');
            if (!res.ok) throw new Error('status ' + res.status);
            report = await res.json();
        } catch (err) {
            console.error('Error loading budgets:', err);
            $('budget-status').textContent = 'Not loaded';
            $('budgets-list').innerHTML = '<p class="text-sm text-slate-500 dark:text-slate-400">Your budgets could not load. <button type="button" onclick="loadBudgets()" class="font-semibold text-emerald-700 dark:text-emerald-400 underline cursor-pointer">Try again</button></p>';
            return;
        }
        limits = {};
        for (const e of report.envelopes || []) if (e.monthly_limit > 0) limits[e.category] = e.monthly_limit;
        render();
    };

    function render() {
        const rows = (report.envelopes || []).filter(e => e.monthly_limit > 0);
        const total = report.total_budget_limit || 0;
        const spent = report.total_budget_spent || 0;
        const days = report.days_remaining;
        const daysText = `${days} day${days === 1 ? '' : 's'} left this month`;

        if (!rows.length) {
            $('budget-label').textContent = 'Spent this month';
            $('budget-spent').textContent = fmtMoney(report.total_expense || 0);
            $('budget-of').textContent = 'No limits set yet';
            $('budget-status').textContent = '';
            $('budget-bar').style.width = '0%';
            $('budgets-list').innerHTML = '<p class="text-sm text-slate-500 dark:text-slate-400 sm:col-span-2">Set a monthly limit for food, transport and more, and see how much you have left. Not sure how much? Use Suggest.</p>';
            return;
        }

        const over = rows.filter(e => e.pace_status === 'exceeded').length;
        $('budget-label').textContent = spent > total ? 'Over your budget by' : 'Left to spend this month';
        $('budget-spent').textContent = fmtMoney(Math.abs(total - spent));
        $('budget-of').textContent = `${fmtMoney(spent)} of ${fmtMoney(total)} used · ${daysText}`;
        $('budget-status').textContent = over ? `${over} over limit` : 'Within limits';
        $('budget-bar').style.width = Math.min(100, Math.round(spent / total * 100)) + '%';

        $('budgets-list').innerHTML = rows.map(e => {
            const state = BARS[e.pace_status] ? e.pace_status : 'ok';
            const pct = Math.min(100, Math.round(e.percent_used));
            const pill = state === 'exceeded' ? `Over by ${fmtMoney(e.spent - e.monthly_limit)}`
                : state === 'warning' ? 'Spending fast'
                : state === 'caution' ? `${pct}% used`
                : `${fmtMoney(Math.floor(Math.max(0, e.remaining / Math.max(1, days))))} a day left`;
            return `
                <div class="space-y-1.5">
                    <div class="flex items-center justify-between gap-2 text-sm">
                        <span class="flex items-center gap-1.5 min-w-0 font-semibold text-slate-800 dark:text-slate-200">
                            <span class="w-2 h-2 rounded-full shrink-0" style="background:${esc(e.color || '#64748B')}"></span>
                            <span class="truncate">${esc(e.category_label || e.category)}</span>
                        </span>
                        <span class="shrink-0 text-xs font-bold px-1.5 py-0.5 rounded-md ${PILLS[state]}">${pill}</span>
                    </div>
                    <div class="w-full bg-slate-200 dark:bg-slate-700 rounded-full h-2 overflow-hidden"><div class="${BARS[state]} h-2 rounded-full" style="width:${pct}%"></div></div>
                    <div class="flex items-center justify-between text-xs text-slate-500 dark:text-slate-400">
                        <span><strong class="font-semibold text-slate-700 dark:text-slate-300">${fmtMoney(e.spent)}</strong> of ${fmtMoney(e.monthly_limit)}</span>
                        <span>${e.remaining < 0 ? '' : fmtMoney(e.remaining) + ' left'}</span>
                    </div>
                </div>`;
        }).join('');
    }

    const show = id => $(id).classList.remove('hidden');
    const hide = id => $(id).classList.add('hidden');
    for (const id of ['budgets-modal', 'suggest-modal']) {
        $(id).querySelectorAll('[data-close]').forEach(b => b.addEventListener('click', () => hide(id)));
    }

    // ─── Set limits ─────────────────────────────────────────────────────────
    $('btn-manage-budgets').addEventListener('click', async () => {
        let cats = [];
        try {
            const res = await fetch('/api/categories');
            if (!res.ok) throw new Error('status ' + res.status);
            const data = await res.json();
            cats = (Array.isArray(data) ? data : data.categories || []).filter(c => c.type === 'expense');
        } catch (err) {
            console.error('Error loading categories:', err);
        }
        if (!report || !cats.length) {
            showToast('Your budgets could not load. Please try again.', 'error');
            return;
        }
        $('budget-input-rows').innerHTML = cats.map(c => {
            const key = c.slug || c.key;
            const name = c.name || c.label;
            return `
                <label class="flex items-center justify-between gap-3">
                    <span class="flex items-center gap-2.5 min-w-0 text-sm font-medium text-slate-800 dark:text-slate-200">
                        ${SpendlyIcons.chip(name, c.color)}<span class="truncate">${esc(name)}</span>
                    </span>
                    <input type="number" step="any" min="0" inputmode="decimal" data-cat="${esc(key)}" value="${limits[key] || ''}" placeholder="No limit" class="input !w-32 shrink-0 text-right font-semibold">
                </label>`;
        }).join('');
        show('budgets-modal');
    });

    $('budgets-form').addEventListener('submit', async function (e) {
        e.preventDefault();
        const btn = this.querySelector('[type=submit]');
        btn.disabled = true;
        const failed = [];
        for (const inp of this.querySelectorAll('input[data-cat]')) {
            const limit = parseFloat(inp.value) || 0;
            if (limit === (limits[inp.dataset.cat] || 0)) continue; // unchanged
            const fd = new FormData();
            fd.set('category', inp.dataset.cat);
            fd.set('limit', limit);
            try {
                const res = await fetch('/api/budgets', { method: 'POST', body: fd });
                if (!res.ok) throw new Error('status ' + res.status);
            } catch (err) {
                console.error('Error saving limit:', err);
                failed.push(inp);
            }
        }
        btn.disabled = false;
        await loadBudgets();
        if (failed.length) {
            // Keep the form open with what was typed, so nothing has to be entered again.
            showToast(`${failed.length} limit${failed.length === 1 ? ' was' : 's were'} not saved. Please try again.`, 'error');
            return;
        }
        hide('budgets-modal');
        showToast('Limits saved');
    });

    // ─── Suggested limits: half for needs, 30% for wants, 20% for savings ───
    function preview() {
        const income = parseFloat($('suggest-income').value) || 0;
        $('suggest-needs').textContent = fmtMoney(Math.round(income * 0.5));
        $('suggest-wants').textContent = fmtMoney(Math.round(income * 0.3));
        $('suggest-savings').textContent = fmtMoney(Math.round(income * 0.2));
    }
    $('suggest-income').addEventListener('input', preview);
    $('btn-suggest-budgets').addEventListener('click', () => {
        $('suggest-income').value = report && report.monthly_income > 0 ? report.monthly_income : '';
        $('suggest-note').classList.toggle('hidden', !Object.keys(limits).length);
        preview();
        show('suggest-modal');
    });
    $('suggest-form').addEventListener('submit', async function (e) {
        e.preventDefault();
        const btn = this.querySelector('[type=submit]');
        btn.disabled = true;
        const fd = new FormData();
        fd.set('base_income', parseFloat($('suggest-income').value) || 0);
        try {
            const res = await fetch('/api/budgets/auto-503020', { method: 'POST', body: fd });
            const data = await res.json().catch(() => ({}));
            if (!res.ok) throw new Error(data.error || 'The limits could not be saved. Please try again.');
            hide('suggest-modal');
            showToast('Limits saved');
            await loadBudgets();
        } catch (err) {
            showToast(err.message, 'error');
        } finally {
            btn.disabled = false;
        }
    });

    loadBudgets();
})();
