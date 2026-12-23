/**
 * Tailwind config for Spendly's compiled stylesheet
 * (internal/app/templates/css/tailwind.css). Rebuild after changing any
 * template, script or this file:  ./scripts/build-css.sh
 *
 * Merged from the per-page configs the pages used with the Tailwind Play CDN.
 */
module.exports = {
  content: [
    './internal/app/templates/**/*.{html,js}',
    './internal/app/**/*.go',
  ],
  darkMode: 'class',
  theme: {
    extend: {
      fontFamily: {
        sans: ['Inter', 'sans-serif'],
        heading: ['"Plus Jakarta Sans"', 'Inter', 'sans-serif'],
      },
      colors: {
        offwhite: '#F4F7F5',
        // Spendly's forest green. It replaces Tailwind's emerald, so every
        // emerald-* class in the templates is this brand colour.
        emerald: {
          50: '#EEF7F2', 100: '#D6ECDF', 200: '#AFD9C2', 300: '#7DC2A0', 400: '#4FB084',
          500: '#1F8A5B', 600: '#12724A', 700: '#0B5D3B', 800: '#084A30', 900: '#063A26', 950: '#04241A',
        },
        // Dark-mode surfaces that sat between slate-900 and slate-950.
        // inset = form fields/segmented controls, deep = modal panels,
        // raised = hero/featured cards on the slate-950 page background.
        surface: {
          raised: '#111923',
          inset: '#0D1627',
          deep: '#0B1329',
        },
      },
    },
  },
};
