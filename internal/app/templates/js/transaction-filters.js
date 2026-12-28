// Native selects remain the source of truth and the fallback on older browsers.
(() => {
    const strip = document.getElementById('tx-filter-strip');
    if (!strip || !('showPopover' in HTMLElement.prototype)) return;
    const mobile = matchMedia('(max-width: 767.98px)');
    const menu = document.createElement('div');
    menu.id = 'tx-filter-menu';
    menu.className = 'tx-filter-menu';
    menu.setAttribute('popover', 'auto');
    menu.setAttribute('role', 'group');
    strip.after(menu);
    let trigger;
    const dismiss = () => {
        if (menu.matches(':popover-open')) menu.hidePopover();
    };
    const focusItem = item => {
        if (!item) return;
        item.focus({ preventScroll: true });
        const row = item.getBoundingClientRect();
        const panel = menu.getBoundingClientRect();
        if (row.top < panel.top) menu.scrollTop -= panel.top - row.top + 4;
        if (row.bottom > panel.bottom) menu.scrollTop += row.bottom - panel.bottom + 4;
    };
    const choose = (select, item) => {
        select.value = item.value;
        select.dispatchEvent(new Event('change', { bubbles: true }));
        dismiss();
        trigger?.focus({ preventScroll: true });
    };
    for (const select of strip.querySelectorAll('select')) {
        const label = select.parentElement.querySelector('.tx-filter-label');
        const control = document.createElement('button');
        control.type = 'button';
        control.className = 'tx-filter-trigger';
        control.setAttribute('aria-controls', menu.id);
        control.setAttribute('aria-expanded', 'false');
        const updateName = () => control.setAttribute('aria-label', `${label.textContent}: ${select.selectedOptions[0]?.textContent.trim() || ''}`);
        updateName();
        select.addEventListener('change', updateName);
        control.addEventListener('click', () => {
            if (!mobile.matches) return;
            if (menu.matches(':popover-open') && trigger === control) { dismiss(); return; }
            trigger?.setAttribute('aria-expanded', 'false');
            trigger = control;
            updateName();
            menu.replaceChildren();
            menu.setAttribute('aria-label', `${label.textContent} options`);
            let group;
            for (const option of select.options) {
                if (option.hidden || option.disabled || option.parentElement.disabled) continue;
                if (option.parentElement.tagName === 'OPTGROUP' && group !== option.parentElement) {
                    group = option.parentElement;
                    const heading = document.createElement('p');
                    heading.textContent = group.label;
                    menu.append(heading);
                }
                const item = document.createElement('button');
                item.type = 'button';
                item.textContent = option.textContent.trim();
                item.setAttribute('aria-pressed', String(option.selected));
                if (option.selected) {
                    const check = document.createElement('span');
                    check.textContent = '✓';
                    check.setAttribute('aria-hidden', 'true');
                    item.append(check);
                }
                item.addEventListener('click', () => choose(select, option));
                menu.append(item);
            }
            const bounds = strip.getBoundingClientRect();
            const height = window.visualViewport?.height ?? window.innerHeight;
            menu.style.left = `${bounds.left}px`;
            menu.style.width = `${bounds.width}px`;
            menu.style.top = '0px';
            menu.style.maxHeight = '';
            if (!menu.matches(':popover-open')) menu.showPopover();
            const measured = menu.offsetHeight;
            const below = height - bounds.bottom - 8;
            const above = bounds.top - 8;
            const opensAbove = below < measured && above > below;
            const room = Math.max(1, opensAbove ? above : below);
            menu.style.maxHeight = `${Math.min(measured, room)}px`;
            menu.style.top = `${opensAbove ? bounds.top - 4 - menu.offsetHeight : bounds.bottom + 4}px`;
            control.setAttribute('aria-expanded', 'true');
            menu.scrollTop = 0;
            focusItem(menu.querySelector('[aria-pressed="true"]') || menu.querySelector('button'));
        });
        select.after(control);
    }
    menu.addEventListener('toggle', () => {
        if (!menu.matches(':popover-open')) trigger?.setAttribute('aria-expanded', 'false');
    });
    menu.addEventListener('keydown', event => {
        if (event.key === 'Escape') {
            event.preventDefault();
            dismiss();
            trigger?.focus({ preventScroll: true });
        }
        if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
        event.preventDefault();
        const items = [...menu.querySelectorAll('button')];
        const index = items.indexOf(document.activeElement);
        focusItem(items[(index + (event.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length]);
    });
    mobile.addEventListener('change', dismiss);
    window.addEventListener('resize', dismiss);
    window.addEventListener('scroll', event => { if (!menu.contains(event.target)) dismiss(); }, { passive: true, capture: true });
    strip.setAttribute('data-compact-menus', '');
})();
