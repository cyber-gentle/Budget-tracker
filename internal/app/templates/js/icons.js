// ─── Shared icon helpers (window.SpendlyIcons) ──────────────────────────────
// Category SVGs and initial chips, loaded before the page renderers.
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

    // Lucide paths credited below. Category IDs stay the same in the ledger.
    const categoryIcons = {
        'utensils': ['#FDF1D6', '#3A2E14', '#D97706', '#FBBF24', `<path d="M3 2v7c0 1.1.9 2 2 2h4a2 2 0 0 0 2-2V2"/><path d="M7 2v20"/><path d="M21 15V2a5 5 0 0 0-5 5v6c0 1.1.9 2 2 2h3Zm0 0v7"/>`],
        'shopping-cart': ['#E6F4EA', '#173322', '#15803D', '#4ADE80', `<circle cx="8" cy="21" r="1"/><circle cx="19" cy="21" r="1"/><path d="M2.05 2.05h2l2.66 12.42a2 2 0 0 0 2 1.58h9.78a2 2 0 0 0 1.95-1.57l1.65-7.43H5.12"/>`],
        'plane': ['#E3EFFC', '#162944', '#2563EB', '#60A5FA', `<path d="M17.8 19.2 16 11l3.5-3.5C21 6 21.5 4 21 3c-1-.5-3 0-4.5 1.5L13 8 4.8 6.2c-.5-.1-.9.1-1.1.5l-.3.5c-.2.5-.1 1 .3 1.3L9 12l-2 3H4l-1 1 3 2 2 3 1-1v-3l3-2 3.5 5.3c.3.4.8.5 1.3.3l.5-.2c.4-.3.6-.7.5-1.2z"/>`],
        'shopping-bag': ['#FEF3C7', '#3B2A10', '#D97706', '#FBBF24', `<path d="M16 10a4 4 0 0 1-8 0"/><path d="M3.103 6.034h17.794"/><path d="M3.4 5.467a2 2 0 0 0-.4 1.2V20a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6.667a2 2 0 0 0-.4-1.2l-2-2.667A2 2 0 0 0 17 2H7a2 2 0 0 0-1.6.8z"/>`],
        'receipt': ['#EFE8FD', '#2A1D42', '#7C3AED', '#A78BFA', `<path d="M4 2v20l2-1 2 1 2-1 2 1 2-1 2 1 2-1 2 1V2l-2 1-2-1-2 1-2-1-2 1-2-1-2 1Z"/><path d="M16 8h-6a2 2 0 1 0 0 4h4a2 2 0 1 1 0 4H8"/><path d="M12 17.5v-11"/>`],
        'graduation-cap': ['#E0F2FE', '#123042', '#0284C7', '#38BDF8', `<path d="M21.42 10.922a1 1 0 0 0-.019-1.838L12.83 5.18a2 2 0 0 0-1.66 0L2.6 9.08a1 1 0 0 0 0 1.832l8.57 3.908a2 2 0 0 0 1.66 0z"/><path d="M22 10v6"/><path d="M6 12.5V16a6 3 0 0 0 12 0v-3.5"/>`],
        'heart-pulse': ['#FCE7EB', '#3F1620', '#E11D48', '#FB7185', `<path d="M2 9.5a5.5 5.5 0 0 1 9.591-3.676.56.56 0 0 0 .818 0A5.49 5.49 0 0 1 22 9.5c0 2.29-1.5 4-3 5.5l-5.492 5.313a2 2 0 0 1-3 .019L5 15c-1.5-1.5-3-3.2-3-5.5"/><path d="M3.22 13H9.5l.5-1 2 4.5 2-7 1.5 3.5h5.27"/>`],
        'film': ['#FCE7F3', '#3D162C', '#DB2777', '#F472B6', `<rect width="18" height="18" x="3" y="3" rx="2"/><path d="M7 3v18"/><path d="M3 7.5h4"/><path d="M3 12h18"/><path d="M3 16.5h4"/><path d="M17 3v18"/><path d="M17 7.5h4"/><path d="M17 16.5h4"/>`],
        'user': ['#E0E7FF', '#1E2346', '#4F46E5', '#818CF8', `<path d="M19 21v-2a4 4 0 0 0-4-4H9a4 4 0 0 0-4 4v2"/><circle cx="12" cy="7" r="4"/>`],
        'wallet': ['#E3F3E6', '#163322', '#144E2D', '#4ADE80', `<path d="M19 7V4a1 1 0 0 0-1-1H5a2 2 0 0 0 0 4h15a1 1 0 0 1 1 1v4h-3a2 2 0 0 0 0 4h3a1 1 0 0 0 1-1v-2a1 1 0 0 0-1-1"/><path d="M3 5v14a2 2 0 0 0 2 2h15a1 1 0 0 0 1-1v-4"/>`],
        'briefcase': ['#E3F3E6', '#163322', '#15803D', '#4ADE80', `<path d="M16 20V4a2 2 0 0 0-2-2h-4a2 2 0 0 0-2 2v16"/><rect width="20" height="14" x="2" y="6" rx="2"/>`],
        'building-2': ['#CCFBF1', '#123532', '#0F766E', '#2DD4BF', `<path d="M10 12h4"/><path d="M10 8h4"/><path d="M14 21v-3a2 2 0 0 0-4 0v3"/><path d="M6 10H4a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2V9a2 2 0 0 0-2-2h-2"/><path d="M6 21V5a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2v16"/>`],
        'piggy-bank': ['#FEF3C7', '#3B2A10', '#D97706', '#FBBF24', `<path d="M11 17h3v2a1 1 0 0 0 1 1h2a1 1 0 0 0 1-1v-3a3.16 3.16 0 0 0 2-2h1a1 1 0 0 0 1-1v-2a1 1 0 0 0-1-1h-1a5 5 0 0 0-2-4V3a4 4 0 0 0-3.2 1.6l-.3.4H11a6 6 0 0 0-6 6v1a5 5 0 0 0 2 4v3a1 1 0 0 0 1 1h2a1 1 0 0 0 1-1z"/><path d="M16 10h.01"/><path d="M2 8v1a2 2 0 0 0 2 2h1"/>`],
        'trending-up': ['#D1FAE5', '#123828', '#059669', '#34D399', `<path d="M16 7h6v6"/><path d="m22 7-8.5 8.5-5-5L2 17"/>`],
        'ellipsis': ['#F1F3F0', '#232824', '#6B7280', '#9CA3AF', `<circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/><circle cx="5" cy="12" r="1"/>`],
        'house': ['#EFE8FD', '#2A1D42', '#7C3AED', '#A78BFA', `<path d="M15 21v-8a1 1 0 0 0-1-1h-4a1 1 0 0 0-1 1v8"/><path d="M3 10a2 2 0 0 1 .709-1.528l7-6a2 2 0 0 1 2.582 0l7 6A2 2 0 0 1 21 10v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`],
        'rotate-ccw': ['#D1FAE5', '#123828', '#059669', '#34D399', `<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/>`],
        'arrow-left-right': ['#E0F2FE', '#123042', '#0284C7', '#38BDF8', `<path d="M8 3 4 7l4 4"/><path d="M4 7h16"/><path d="m16 21 4-4-4-4"/><path d="M20 17H4"/>`],
    };
    const categoryIDs = {
        food: 'utensils',
        groceries: 'shopping-cart',
        transport: 'plane',
        travel: 'plane',
        housing: 'house',
        entertainment: 'film',
        shopping: 'shopping-bag',
        healthcare: 'heart-pulse',
        education: 'graduation-cap',
        bills: 'receipt',
        personal: 'user',
        savings: 'piggy-bank',
        other: 'ellipsis',
        other_income: 'ellipsis',
        salary: 'wallet',
        freelance: 'briefcase',
        business: 'building-2',
        pocket_money: 'piggy-bank',
        investments: 'trending-up',
        rental: 'house',
        gifts: 'piggy-bank',
        refunds: 'rotate-ccw',
        __transfer: 'arrow-left-right',
    };

    function categoryChip(key, label, color, cls) {
        if (!Object.hasOwn(categoryIDs, key)) return chip(label, color, cls);
        const icon = categoryIDs[key];
        const [bg, nightBG, fg, nightFG, paths] = categoryIcons[icon];
        return `<span aria-hidden="true" class="category-icon inline-flex items-center justify-center shrink-0 rounded-lg ${cls || 'w-8 h-8'}" data-category-icon="${icon}" style="--category-bg:${bg};--category-fg:${fg};--category-dark-bg:${nightBG};--category-dark-fg:${nightFG}"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" focusable="false">${paths}</svg></span>`;
    }

    window.SpendlyIcons = { strip, chip, categoryChip, esc };
})();

/* Lucide and Feather icon notices
ISC License

Copyright (c) 2026 Lucide Icons and Contributors

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.

---

The following Lucide icons are derived from the Feather project:

airplay, alert-circle, alert-octagon, alert-triangle, aperture, arrow-down-circle, arrow-down-left, arrow-down-right, arrow-down, arrow-left-circle, arrow-left, arrow-right-circle, arrow-right, arrow-up-circle, arrow-up-left, arrow-up-right, arrow-up, at-sign, calendar, cast, check, chevron-down, chevron-left, chevron-right, chevron-up, chevrons-down, chevrons-left, chevrons-right, chevrons-up, circle, clipboard, clock, code, columns, command, compass, corner-down-left, corner-down-right, corner-left-down, corner-left-up, corner-right-down, corner-right-up, corner-up-left, corner-up-right, crosshair, database, divide-circle, divide-square, dollar-sign, download, external-link, feather, frown, hash, headphones, help-circle, info, italic, key, layout, life-buoy, link-2, link, loader, lock, log-in, log-out, maximize, meh, minimize, minimize-2, minus-circle, minus-square, minus, monitor, moon, more-horizontal, more-vertical, move, music, navigation-2, navigation, octagon, pause-circle, percent, plus-circle, plus-square, plus, power, radio, rss, search, server, share, shopping-bag, sidebar, smartphone, smile, square, table-2, tablet, target, terminal, trash-2, trash, triangle, tv, type, upload, x-circle, x-octagon, x-square, x, zoom-in, zoom-out

The MIT License (MIT) (for the icons listed above)

Copyright (c) 2013-present Cole Bemis

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
*/
