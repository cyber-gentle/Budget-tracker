// Phone keyboard: keep the field being typed in on screen. Android shrinks the page
// itself (interactive-widget in the viewport tag); browsers that lay the keyboard
// over the page instead get its height in --keyboard, which lifts the pop-ups.
(function () {
    const vv = window.visualViewport;
    if (!vv) return;
    const root = document.documentElement;
    const isField = el => !!el && el.matches('textarea, select, input:not([type=checkbox]):not([type=radio]):not([type=range]):not([type=file]):not([type=color]):not([type=button]):not([type=submit])');
    let width = 0, tallest = 0;
    function update() {
        const visible = Math.round(vv.height * vv.scale);
        if (window.innerWidth !== width) { width = window.innerWidth; tallest = 0; }
        tallest = Math.max(tallest, visible, window.innerHeight);
        const open = isField(document.activeElement) && tallest - visible > 150;
        const covered = open ? Math.max(0, window.innerHeight - visible) : 0;
        root.style.setProperty('--keyboard', covered + 'px');
        root.classList.toggle('keyboard-open', open);
        if (open) document.activeElement.scrollIntoView({ block: 'center' });
    }
    vv.addEventListener('resize', update);
    document.addEventListener('focusin', update);
    document.addEventListener('focusout', () => setTimeout(update, 0));
    update();
})();
