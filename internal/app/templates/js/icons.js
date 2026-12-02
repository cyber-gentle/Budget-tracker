// ─── Shared icon helpers (window.SpendlyIcons) ──────────────────────────────
// Emoji-free, professional icon rendering: a tinted chip with the entity's
// initial, coloured from the entity's own palette entry. Loaded on every page
// before any page script so inline render callbacks can rely on it.
(function initSpendlyIcons() {
    const EMOJI_RE = /[\u{1F000}-\u{1FAFF}\u{2600}-\u{27BF}\u{2B00}-\u{2BFF}\u{FE0F}\u{1F1E6}-\u{1F1FF}\u{2190}-\u{21FF}]/gu;

    // Remove emoji from a string and trim the leftovers.
    function strip(s) {
        return String(s == null ? '' : s).replace(EMOJI_RE, '').trim();
    }

    // Escape for HTML interpolation.
    function esc(s) {
        return String(s == null ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    // A rounded chip with the label's initial on a tinted background.
    // cls overrides the default size classes; colour falls back to slate.
    function chip(label, color, cls) {
        const letter = (strip(label).charAt(0) || '•').toUpperCase();
        const c = /^#[0-9A-Fa-f]{6}$/.test(color || '') ? color : '#64748B';
        return `<span aria-hidden="true" class="inline-flex items-center justify-center shrink-0 rounded-lg font-bold select-none ${cls || 'w-8 h-8 text-xs'}" style="background:${esc(c)}1f;color:${esc(c)}">${esc(letter)}</span>`;
    }

    window.SpendlyIcons = { strip, chip, esc };
})();
