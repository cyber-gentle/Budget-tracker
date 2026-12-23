// Dates are calendar days: "2026-12-24T00:30:00Z" means the 24th wherever it is read.
// Tells the server which day it is for this person.
(function () {
    try {
        const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
        if (zone) document.cookie = 'tz=' + encodeURIComponent(zone) + ';path=/;max-age=31536000;samesite=lax' + (location.protocol === 'https:' ? ';secure' : '');
    } catch (e) {}
})();

// Today, or another Date, as YYYY-MM-DD on this person's own clock.
function dayISO(date) {
    const d = date || new Date();
    return d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0');
}

// The calendar day of a stored date, without shifting it between time zones.
function parseDay(iso) {
    const m = /^(\d{4})-(\d{2})-(\d{2})/.exec(iso || '');
    return m ? new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])) : new Date(iso);
}
