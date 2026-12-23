// Shared behaviour for the page chrome in layout.html (header controls,
// profile menu and modal, mobile "More" sheet). Loaded on every signed-in page
// except the dashboard, which still has its own header script.
(function initSpendlyHeader() {
    const themeToggleBtn = document.getElementById('theme-toggle-btn');
    const themeToggleDropdownBtn = document.getElementById('btn-toggle-theme-dropdown');
    const themeIconSun = document.getElementById('theme-icon-sun');
    const themeIconMoon = document.getElementById('theme-icon-moon');
    const themeToggleText = document.getElementById('theme-toggle-text');
    const themeLabelDropdown = document.getElementById('theme-label-dropdown');

    function updateThemeUI(isDark) {
        if (isDark) {
            document.documentElement.classList.add('dark');
            if (themeIconSun) themeIconSun.classList.remove('hidden');
            if (themeIconMoon) themeIconMoon.classList.add('hidden');
            if (themeToggleText) themeToggleText.textContent = 'Dark';
            if (themeLabelDropdown) themeLabelDropdown.textContent = 'Dark';
        } else {
            document.documentElement.classList.remove('dark');
            if (themeIconSun) themeIconSun.classList.add('hidden');
            if (themeIconMoon) themeIconMoon.classList.remove('hidden');
            if (themeToggleText) themeToggleText.textContent = 'Light';
            if (themeLabelDropdown) themeLabelDropdown.textContent = 'Light';
        }
        try {
            if (typeof refreshChartThemes === 'function') refreshChartThemes(isDark);
            if (typeof window.currentReport !== 'undefined' && typeof renderCashFlowChart === 'function' && window.currentReport) {
                renderCashFlowChart(window.currentReport.timeline);
            }
            if (typeof window.chartInstance !== 'undefined' && typeof window.netWorthData !== 'undefined' && typeof renderChart === 'function' && window.chartInstance && window.netWorthData) {
                renderChart(window.netWorthData.trend);
            }
            if (typeof window.currentForecast !== 'undefined' && typeof drawChart === 'function' && window.currentForecast) {
                drawChart(window.currentForecast);
            }
        } catch (e) {}
    }

    function toggleTheme() {
        const currentDark = document.documentElement.classList.contains('dark');
        const newDark = !currentDark;
        try {
            localStorage.setItem('spendly-theme', newDark ? 'dark' : 'light');
            localStorage.setItem('spendly_theme', newDark ? 'dark' : 'light');
        } catch (e) {}
        updateThemeUI(newDark);
    }

    if (themeToggleBtn) {
        themeToggleBtn.addEventListener('click', (e) => {
            e.preventDefault();
            toggleTheme();
        });
    }
    if (themeToggleDropdownBtn) {
        themeToggleDropdownBtn.addEventListener('click', (e) => {
            e.preventDefault();
            e.stopPropagation();
            toggleTheme();
        });
    }

    // Sync theme on page load
    updateThemeUI(document.documentElement.classList.contains('dark'));

    // ─── User Profile Menu Dropdown ──────────────────────────────────────────
    const btnUserMenu = document.getElementById('btn-user-menu');
    const userDropdownMenu = document.getElementById('user-dropdown-menu');
    if (btnUserMenu && userDropdownMenu) {
        btnUserMenu.addEventListener('click', (e) => {
            e.preventDefault();
            e.stopPropagation();
            userDropdownMenu.classList.toggle('hidden');
        });
        document.addEventListener('click', (e) => {
            if (!userDropdownMenu.contains(e.target) && !btnUserMenu.contains(e.target)) {
                userDropdownMenu.classList.add('hidden');
            }
        });
    }

    // ─── Header & Dropdown Actions: Export, Categories, Profile ──────────────
    // Export buttons are wired by js/export.js (shared with the dashboard).

    const btnOpenCategoryMenu = document.getElementById('btn-open-category-modal-menu');
    if (btnOpenCategoryMenu) {
        btnOpenCategoryMenu.addEventListener('click', (e) => {
            e.preventDefault();
            if (userDropdownMenu) userDropdownMenu.classList.add('hidden');
            const catModal = document.getElementById('category-modal');
            if (catModal) {
                catModal.classList.remove('hidden');
            } else if (typeof openCategoryModal === 'function') {
                openCategoryModal('expense');
            } else {
                window.location.href = '/dashboard?action=categories';
            }
        });
    }

    // Profile Modal Controller
    const btnOpenProfileModal = document.getElementById('btn-open-profile-modal');
    const profileModal = document.getElementById('profile-modal');
    const profileModalClose = document.getElementById('profile-modal-close');
    const profileCancelBtn = document.getElementById('profile-cancel-btn');
    const profileForm = document.getElementById('profile-form');
    const profileError = document.getElementById('profile-error');
    const profileSubmitBtn = document.getElementById('profile-submit-btn');
    const btnTogglePass = document.getElementById('btn-toggle-password-fields');
    const passFieldsContainer = document.getElementById('password-fields-container');
    const passToggleChevron = document.getElementById('password-toggle-chevron');

    let savedCurrency = '';
    if (btnOpenProfileModal) {
        btnOpenProfileModal.addEventListener('click', async (e) => {
            e.preventDefault();
            if (userDropdownMenu) userDropdownMenu.classList.add('hidden');
            if (profileModal) {
                if (profileError) profileError.classList.add('hidden');
                const curPass = document.getElementById('profile-current-pass');
                const newPass = document.getElementById('profile-new-pass');
                const confPass = document.getElementById('profile-confirm-pass');
                if (curPass) curPass.value = '';
                if (newPass) newPass.value = '';
                if (confPass) confPass.value = '';
                if (passFieldsContainer) passFieldsContainer.classList.add('hidden');
                if (passToggleChevron) passToggleChevron.classList.remove('rotate-180');

                try {
                    const res = await fetch('/api/profile');
                    if (res.ok) {
                        const prof = await res.json();
                        const fn = document.getElementById('profile-fullname');
                        const em = document.getElementById('profile-email');
                        const cur = document.getElementById('profile-currency');
                        if (fn) fn.value = prof.full_name || '';
                        if (em) em.value = prof.email || '';
                        if (cur && prof.currency) cur.value = savedCurrency = prof.currency;
                    }
                } catch (err) {
                    console.error('Error fetching profile:', err);
                }
                profileModal.classList.remove('hidden');
            } else {
                window.location.href = '/dashboard?action=profile';
            }
        });
    }

    function closeProfileModal() {
        if (profileModal) profileModal.classList.add('hidden');
        if (profileError) profileError.classList.add('hidden');
    }

    if (profileModalClose) profileModalClose.addEventListener('click', closeProfileModal);
    if (profileCancelBtn) profileCancelBtn.addEventListener('click', closeProfileModal);

    if (btnTogglePass && passFieldsContainer) {
        btnTogglePass.addEventListener('click', () => {
            passFieldsContainer.classList.toggle('hidden');
            if (passToggleChevron) passToggleChevron.classList.toggle('rotate-180');
        });
    }

    if (profileForm) {
        profileForm.addEventListener('submit', async function (e) {
            e.preventDefault();
            if (profileError) profileError.classList.add('hidden');

            const fnEl = document.getElementById('profile-fullname');
            const emEl = document.getElementById('profile-email');
            const curEl = document.getElementById('profile-currency');
            const curPassEl = document.getElementById('profile-current-pass');
            const newPassEl = document.getElementById('profile-new-pass');
            const confPassEl = document.getElementById('profile-confirm-pass');

            const fullName = fnEl ? fnEl.value.trim() : '';
            const email = emEl ? emEl.value.trim() : '';
            const currency = curEl ? curEl.value : '';
            const currentPass = curPassEl ? curPassEl.value : '';
            const newPass = newPassEl ? newPassEl.value : '';
            const confirmPass = confPassEl ? confPassEl.value : '';

            if (newPass) {
                if (newPass.length < 6) {
                    if (profileError) {
                        profileError.textContent = 'New password must be at least 6 characters.';
                        profileError.classList.remove('hidden');
                    }
                    return;
                }
                if (!currentPass) {
                    if (profileError) {
                        profileError.textContent = 'Please enter your current password to set a new password.';
                        profileError.classList.remove('hidden');
                    }
                    return;
                }
                if (newPass !== confirmPass) {
                    if (profileError) {
                        profileError.textContent = 'New passwords do not match.';
                        profileError.classList.remove('hidden');
                    }
                    return;
                }
            }

            if (profileSubmitBtn) {
                profileSubmitBtn.disabled = true;
                profileSubmitBtn.innerHTML = '<span>Saving...</span>';
            }

            try {
                const fd = new FormData();
                fd.set('full_name', fullName);
                fd.set('email', email);
                if (currency && savedCurrency) fd.set('currency', currency); // never send a choice that was not loaded first
                if (newPass) {
                    fd.set('current_password', currentPass);
                    fd.set('new_password', newPass);
                }

                const res = await fetch('/api/profile', {
                    method: 'POST',
                    body: fd
                });

                const data = await res.json();
                if (!res.ok) {
                    if (profileError) {
                        profileError.textContent = data.error || 'Failed to update profile.';
                        profileError.classList.remove('hidden');
                    }
                } else {
                    const badge = document.getElementById('user-avatar-badge');
                    const dropFullname = document.getElementById('dropdown-fullname');
                    const dropEmail = document.getElementById('dropdown-email');
                    const user = data.user || {};
                    const name = user.full_name || user.username;
                    if (badge && name) badge.textContent = name.charAt(0).toUpperCase();
                    if (dropFullname && name) dropFullname.textContent = name;
                    if (dropEmail && user.email) dropEmail.textContent = user.email;

                    closeProfileModal();
                    // Every amount on the page carries the currency, so open it afresh.
                    if (user.currency && user.currency !== savedCurrency) setTimeout(() => location.reload(), 1000);
                    showToast('Profile saved');
                }
            } catch (err) {
                console.error('Error updating profile:', err);
                if (profileError) {
                    profileError.textContent = 'A network error occurred. Please try again.';
                    profileError.classList.remove('hidden');
                }
            } finally {
                if (profileSubmitBtn) {
                    profileSubmitBtn.disabled = false;
                    profileSubmitBtn.innerHTML = '<span>Save Changes</span>';
                }
            }
        });
    }
})();

function initMobileMoreSheet() {
    const navMobileMore = document.getElementById('btn-nav-mobile-more');
    const mobileMoreSheet = document.getElementById('mobile-more-sheet');
    const btnCloseMoreSheet = document.getElementById('btn-close-more-sheet');

    if (navMobileMore && mobileMoreSheet) {
        navMobileMore.addEventListener('click', (e) => {
            e.preventDefault();
            mobileMoreSheet.classList.remove('hidden');
        });
    }
    if (btnCloseMoreSheet && mobileMoreSheet) {
        btnCloseMoreSheet.addEventListener('click', (e) => {
            e.preventDefault();
            mobileMoreSheet.classList.add('hidden');
        });
    }
    if (mobileMoreSheet) {
        mobileMoreSheet.addEventListener('click', (e) => {
            if (e.target === mobileMoreSheet) mobileMoreSheet.classList.add('hidden');
        });
    }

    // Same tiles on every page: open the page's modal when it has one, else go to the dashboard's.
    const btnSheetCategories = document.getElementById('btn-sheet-categories');
    if (btnSheetCategories) {
        btnSheetCategories.addEventListener('click', () => {
            if (mobileMoreSheet) mobileMoreSheet.classList.add('hidden');
            const catModal = document.getElementById('category-modal');
            if (catModal) catModal.classList.remove('hidden');
            else window.location.href = '/dashboard?action=categories';
        });
    }
    const btnSheetProfile = document.getElementById('btn-sheet-profile');
    const profModal = document.getElementById('profile-modal');
    if (btnSheetProfile && profModal) {
        btnSheetProfile.addEventListener('click', (e) => {
            e.preventDefault();
            if (mobileMoreSheet) mobileMoreSheet.classList.add('hidden');
            profModal.classList.remove('hidden');
        });
    }
}

// Only bind the shared sheet; pages with their own sheet handle it themselves.
if (document.querySelector('#mobile-more-sheet[data-shared-sheet]')) {
    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', initMobileMoreSheet);
    } else {
        initMobileMoreSheet();
    }
}

// ─── Chart theming (the CSS variables in globals.css are the palette source) ─
function chartThemeColors() {
    const css = getComputedStyle(document.documentElement);
    const v = name => css.getPropertyValue(name).trim();
    return {
        grid: v('--chart-grid'),
        tick: v('--chart-tick'),
        legend: v('--chart-legend'),
        surface: v('--chart-surface'),
    };
}

// Re-theme every live Chart.js instance from the current CSS variables.
function refreshChartThemes() {
    if (typeof Chart === 'undefined' || !Chart.instances) return;
    const c = chartThemeColors();
    Object.values(Chart.instances).forEach(chart => {
        const o = chart.options;
        if (o && o.scales) {
            Object.values(o.scales).forEach(scale => {
                if (scale.ticks) scale.ticks.color = c.tick;
                if (scale.grid) scale.grid.color = c.grid;
            });
        }
        if (o && o.plugins && o.plugins.legend && o.plugins.legend.labels) {
            o.plugins.legend.labels.color = c.legend;
        }
        // Donut/pie segments get the page-surface border so slices stay separated.
        if (chart.data && chart.data.datasets && (chart.config.type === 'doughnut' || chart.config.type === 'pie')) {
            chart.data.datasets.forEach(ds => {
                if (ds.borderColor) ds.borderColor = c.surface;
            });
        }
        chart.update('none');
    });
}
