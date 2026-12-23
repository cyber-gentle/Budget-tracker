// Phone keyboard: a pop-up form moves to the top of the screen as soon as one of
// its fields is tapped, and is kept short enough to fit above the keyboard. Many
// phones report the keyboard's height; until one does, assume it takes half.
(function () {
    const vv = window.visualViewport;
    if (!vv || !window.matchMedia('(any-pointer: coarse)').matches) return;
    const root = document.documentElement;
    const typed = 'textarea, input:not([type]), input[type=text], input[type=number], input[type=email], input[type=password], input[type=search], input[type=tel], input[type=url]';
    const typingIn = () => {
        const el = document.activeElement;
        return el && el.matches(typed) && !el.readOnly && !el.disabled ? el : null;
    };
    let width = 0, tallest = 0, reported = false, wait;

    function update() {
        const visible = Math.round(vv.height * vv.scale);
        if (window.innerWidth !== width) { width = window.innerWidth; tallest = 0; }
        tallest = Math.max(tallest, visible, window.innerHeight);
        const field = typingIn();
        const shown = tallest - visible > 150;
        if (field && shown) reported = true;
        // On phones that report it, no keyboard means it was closed with the back button.
        const on = !!field && (shown || !reported || opening);
        root.style.setProperty('--room', (shown ? visible : Math.round(tallest * 0.5)) + 'px');
        root.style.setProperty('--shift', Math.round(vv.offsetTop) + 'px');
        const popup = on && field.closest('.fixed.inset-0.items-center, .sa-panel');
        root.classList.toggle('typing', !!popup);
        root.classList.toggle('typing-page', on && !popup);
        root.classList.toggle('keyboard-open', on);
        if (on) reveal(field, !!popup, shown ? visible : tallest * 0.5);
    }
    function reveal(field, popup, room) {
        if (popup) return field.scrollIntoView({ block: 'center', inline: 'nearest' });
        const r = field.getBoundingClientRect();
        if (r.top < 72 || r.bottom > room - 12) window.scrollBy(0, r.top - Math.max(80, room * 0.35));
    }

    let opening = false;
    document.addEventListener('focusin', () => {
        clearTimeout(wait);
        opening = true;
        update();
        // The keyboard slides in after the tap; look again once it has settled.
        wait = setTimeout(() => { opening = false; update(); }, 700);
    });
    // Not at once: moving the form would make the tap that caused this miss its button.
    document.addEventListener('focusout', () => { clearTimeout(wait); wait = setTimeout(() => { opening = false; update(); }, 250); });
    vv.addEventListener('resize', update);
    vv.addEventListener('scroll', () => root.style.setProperty('--shift', Math.round(vv.offsetTop) + 'px'));
})();
