// The server sends the answers to a page's opening API calls inside the page
// (preload.go). The first plain GET for each is answered from there; everything
// after that goes to the server as usual.
(function () {
    const real = window.fetch;
    let data;
    // The page stays unpainted for the moment it takes to fill in (page-filling in
    // globals.css). It is always shown soon after, whatever happens.
    const show = () => {
        const root = document.documentElement;
        if (!root.classList.replace('page-filling', 'page-still')) return;
        setTimeout(() => root.classList.remove('page-still'), 150);
    };
    setTimeout(show, 1000);
    document.addEventListener('DOMContentLoaded', () => setTimeout(show, 600));
    window.fetch = function (url, options) {
        if (data === undefined) {
            const tag = document.getElementById('page-data');
            try { data = tag ? JSON.parse(tag.textContent) : {}; } catch (e) { data = {}; }
        }
        const plain = typeof url === 'string' && (!options || !options.method || options.method === 'GET');
        if (!plain) { data = {}; show(); } // something is being changed, so what came with the page is out of date
        else if (Object.prototype.hasOwnProperty.call(data, url)) {
            const body = JSON.stringify(data[url]);
            delete data[url];
            if (!Object.keys(data).length) setTimeout(show, 50); // time to draw the last of it
            return Promise.resolve(new Response(body, { status: 200, headers: { 'Content-Type': 'application/json' } }));
        }
        return real.apply(this, arguments);
    };
    window.addEventListener('load', () => setTimeout(() => { data = {}; }, 2000));
})();
