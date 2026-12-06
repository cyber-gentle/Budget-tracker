// Spendly Assistant: floating chat over the signed-in user's own finances.
// Proposed changes are shown as a card and only saved after the user taps Confirm.
(function () {
    if (window.__spendlyAssistant) return;
    window.__spendlyAssistant = true;

    const STORE_KEY = 'spendly_assistant_history';
    const MAX_HISTORY = 10;
    const SUGGESTIONS = [
        'How much did I spend this month?',
        'I spent 2000 on lunch today',
    ];

    const css = `
    .sa-fab{position:fixed;right:16px;bottom:calc(160px + env(safe-area-inset-bottom, 0px));z-index:40;width:52px;height:52px;border-radius:16px;border:0;cursor:pointer;
      background:linear-gradient(135deg,#10B981,#0d9488);color:#fff;font-size:22px;box-shadow:0 8px 24px rgba(16,185,129,.35);
      display:flex;align-items:center;justify-content:center;transition:transform .15s}
    .sa-fab:hover{transform:scale(1.06)} .sa-fab:active{transform:scale(.96)}
    @media (min-width:1024px){.sa-fab{right:24px;bottom:24px}}
    .sa-panel{position:fixed;z-index:60;left:8px;right:8px;bottom:calc(8px + env(safe-area-inset-bottom, 0px));height:min(78vh,620px);display:none;flex-direction:column;
      background:#fff;color:#0f172a;border:1px solid #e2e8f0;border-radius:20px;box-shadow:0 20px 50px rgba(15,23,42,.25);overflow:hidden;
      font-family:inherit;font-size:13px}
    @media (min-width:640px){.sa-panel{left:auto;right:24px;bottom:24px;width:380px;height:560px}}
    .sa-panel.sa-open{display:flex}
    .sa-head{display:flex;align-items:center;justify-content:space-between;padding:12px 14px;border-bottom:1px solid #e2e8f0}
    .sa-title{font-weight:700;font-size:14px} .sa-sub{font-size:11px;color:#64748b}
    .sa-icon-btn{background:none;border:0;cursor:pointer;color:#64748b;font-size:18px;line-height:1;padding:4px 6px;border-radius:8px}
    .sa-icon-btn:hover{background:#f1f5f9}
    .sa-body{flex:1;overflow-y:auto;padding:12px 14px;display:flex;flex-direction:column;gap:8px}
    .sa-msg{max-width:85%;padding:8px 11px;border-radius:14px;white-space:pre-wrap;word-wrap:break-word;line-height:1.45}
    .sa-user{align-self:flex-end;background:#10B981;color:#fff;border-bottom-right-radius:4px}
    .sa-bot{align-self:flex-start;background:#f1f5f9;color:#0f172a;border-bottom-left-radius:4px}
    .sa-err{align-self:flex-start;background:#fff1f2;color:#be123c}
    .sa-card{align-self:stretch;border:1px solid #a7f3d0;background:#ecfdf5;border-radius:14px;padding:10px 12px}
    .sa-card-title{font-size:10px;font-weight:700;letter-spacing:.06em;text-transform:uppercase;color:#047857;margin-bottom:4px}
    .sa-card-actions{display:flex;gap:8px;margin-top:8px}
    .sa-card-summary{font-weight:700}
    .sa-card-details{margin:6px 0 0;padding-left:16px;color:#334155}
    .sa-card-details li{margin:2px 0}
    .sa-card.sa-danger{border-color:#fecdd3;background:#fff1f2}
    .sa-card.sa-danger .sa-card-title{color:#be123c}
    .sa-btn-danger{background:#e11d48;color:#fff} .sa-btn-danger:hover{background:#be123c}
    .sa-card.sa-stale{opacity:.55}
    .sa-btn{border:0;border-radius:10px;padding:6px 12px;font-weight:700;font-size:12px;cursor:pointer}
    .sa-btn-primary{background:#10B981;color:#fff} .sa-btn-primary:hover{background:#059669}
    .sa-btn-ghost{background:transparent;color:#475569;border:1px solid #cbd5e1}
    .sa-btn:disabled{opacity:.6;cursor:default}
    .sa-chips{display:flex;flex-wrap:wrap;gap:6px}
    .sa-chip{border:1px solid #e2e8f0;background:#fff;color:#334155;border-radius:999px;padding:5px 10px;font-size:12px;cursor:pointer}
    .sa-chip:hover{border-color:#10B981;color:#047857}
    .sa-foot{display:flex;gap:8px;padding:10px;border-top:1px solid #e2e8f0}
    .sa-input{flex:1;border:1px solid #cbd5e1;border-radius:12px;padding:8px 10px;font:inherit;background:#fff;color:inherit;resize:none;max-height:90px}
    .sa-input:focus{outline:2px solid #10B981;outline-offset:-1px}
    .sa-mic{flex-shrink:0;min-width:37px;padding:6px;font-size:16px}
    .sa-mic[data-state="recording"]{color:#fff;background:#be123c;border-color:#be123c}
    .sa-audio{display:block;max-width:100%;height:36px;margin-top:6px}
    .sa-typing{align-self:flex-start;color:#64748b;font-size:12px;padding:2px 4px}
    html.dark .sa-panel{background:#0f172a;color:#e2e8f0;border-color:#1e293b}
    html.dark .sa-head,html.dark .sa-foot{border-color:#1e293b}
    html.dark .sa-icon-btn:hover{background:#1e293b}
    html.dark .sa-bot{background:#1e293b;color:#e2e8f0}
    html.dark .sa-err{background:#4c0519;color:#fecdd3}
    html.dark .sa-card{background:#022c22;border-color:#065f46}
    html.dark .sa-card-title{color:#6ee7b7}
    html.dark .sa-card-details{color:#cbd5e1}
    html.dark .sa-card.sa-danger{background:#4c0519;border-color:#881337}
    html.dark .sa-card.sa-danger .sa-card-title{color:#fda4af}
    html.dark .sa-chip{background:#0f172a;border-color:#334155;color:#cbd5e1}
    html.dark .sa-btn-ghost{color:#cbd5e1;border-color:#334155}
    html.dark .sa-input{background:#020617;border-color:#334155}`;

    function el(tag, cls, text) {
        const n = document.createElement(tag);
        if (cls) n.className = cls;
        if (text != null) n.textContent = text;
        return n;
    }

    function loadHistory() {
        try {
            const h = JSON.parse(sessionStorage.getItem(STORE_KEY) || '[]');
            return Array.isArray(h) ? h : [];
        } catch (e) { return []; }
    }
    function saveHistory() {
        try { sessionStorage.setItem(STORE_KEY, JSON.stringify(history.slice(-MAX_HISTORY))); } catch (e) { }
    }

    let history = loadHistory();
    let busy = false;
    let pendingCard = null; // only the newest draft can be confirmed
    let fab, panel, body, input, sendBtn;

    function scrollDown() { body.scrollTop = body.scrollHeight; }

    function renderMessage(m) {
        const bubble = el('div', 'sa-msg ' + (m.role === 'user' ? 'sa-user' : 'sa-bot'), m.content);
        body.appendChild(bubble);
        return bubble;
    }

    function renderWelcome() {
        body.appendChild(el('div', 'sa-msg sa-bot',
            "I can draft a transaction or show this month's spending. I run locally and never save a transaction until you confirm it."));
        const chips = el('div', 'sa-chips');
        SUGGESTIONS.forEach(s => {
            const c = el('button', 'sa-chip', s);
            c.type = 'button';
            c.addEventListener('click', () => send(s));
            chips.appendChild(c);
        });
        body.appendChild(chips);
    }

    function renderAll() {
        body.replaceChildren();
        renderWelcome();
        history.forEach(m => {
            if (m.role === 'assistant' && m.content.startsWith('[')) return;
            renderMessage({ role: m.role, content: m.content.replace(/\n\[Draft awaiting[^\]]*\]$/, '') });
        });
        scrollDown();
    }

    function noteOutcome(text) {
        history.push({ role: 'assistant', content: text });
        saveHistory();
    }

    function renderActionCard(action) {
        if (pendingCard) {
            pendingCard.classList.add('sa-stale');
            const old = pendingCard.querySelector('.sa-card-actions');
            if (old) old.replaceChildren(el('span', 'sa-sub', 'Replaced by a newer draft.'));
        }
        const card = el('div', 'sa-card' + (action.danger ? ' sa-danger' : ''));
        pendingCard = card;
        card.appendChild(el('div', 'sa-card-title', action.danger ? 'Please review carefully' : 'Confirm change'));
        card.appendChild(el('div', 'sa-card-summary', action.summary));
        if (Array.isArray(action.details) && action.details.length) {
            const ul = el('ul', 'sa-card-details');
            action.details.forEach(d => ul.appendChild(el('li', null, d)));
            card.appendChild(ul);
        }
        const row = el('div', 'sa-card-actions');
        const confirmLabel = action.kind === 'delete_transaction' ? 'Delete' : 'Confirm';
        const ok = el('button', 'sa-btn ' + (action.danger ? 'sa-btn-danger' : 'sa-btn-primary'), confirmLabel);
        const no = el('button', 'sa-btn sa-btn-ghost', 'Cancel');
        ok.type = no.type = 'button';
        no.addEventListener('click', () => {
            if (pendingCard === card) pendingCard = null;
            row.replaceChildren(el('span', 'sa-sub', 'Cancelled. Nothing was changed.'));
            noteOutcome('[The user cancelled the draft: ' + action.summary + '. Nothing was changed.]');
        });
        ok.addEventListener('click', async () => {
            ok.disabled = no.disabled = true;
            ok.textContent = 'Saving…';
            try {
                const res = await fetch('/api/assistant/confirm', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
                    body: JSON.stringify(action),
                });
                const data = await res.json().catch(() => ({}));
                if (!res.ok) throw new Error(data.error || 'Not saved: something went wrong.');
                if (pendingCard === card) pendingCard = null;
                const done = el('span', 'sa-sub', '✓ Saved. ');
                const refresh = el('a', null, 'Refresh page');
                refresh.href = '#';
                refresh.style.cssText = 'color:#10B981;font-weight:700';
                refresh.addEventListener('click', e => { e.preventDefault(); location.reload(); });
                done.appendChild(refresh);
                row.replaceChildren(done);
                noteOutcome('[The app confirmed this change was saved: ' + action.summary + '.]');
                window.dispatchEvent(new CustomEvent('spendly:data-changed', { detail: action }));
            } catch (err) {
                ok.disabled = no.disabled = false;
                ok.textContent = confirmLabel;
                body.appendChild(el('div', 'sa-msg sa-err', err.message));
                scrollDown();
            }
        });
        row.append(ok, no);
        card.appendChild(row);
        body.appendChild(card);
    }

    async function send(text) {
        text = (text || '').trim();
        if (!text || busy) return;
        cancelCapture();
        stopSpeaking();
        busy = true;
        sendBtn.disabled = true;
        input.value = '';

        const userMsg = { role: 'user', content: text };
        history.push(userMsg);
        renderMessage(userMsg);
        const typing = el('div', 'sa-typing', 'Thinking…');
        body.appendChild(typing);
        scrollDown();

        try {
            const res = await fetch('/api/assistant/chat', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
                body: JSON.stringify({ messages: [userMsg] }),
            });
            const data = await res.json().catch(() => ({}));
            typing.remove();
            if (res.status === 401) { location.href = '/login'; return; }
            if (!res.ok) throw new Error(data.error || 'The assistant is unavailable right now.');
            const botMsg = { role: 'assistant', content: data.reply || '…' };
            const bubble = renderMessage(botMsg);
            speak(data.reply, bubble);
            if (data.action && data.action.summary) {
                botMsg.content += '\n[Draft awaiting the user\'s confirmation: ' + data.action.summary + ']';
                renderActionCard(data.action);
            }
            history.push(botMsg);
            saveHistory();
        } catch (err) {
            typing.remove();
            history.pop(); // don't resend a turn that never got an answer
            body.appendChild(el('div', 'sa-msg sa-err', err.message || 'Network error'));
        } finally {
            busy = false;
            sendBtn.disabled = false;
            scrollDown();
            input.focus();
        }
    }

    function open() {
        panel.classList.add('sa-open'); fab.style.display = 'none'; input.focus(); scrollDown();
    }
    function close() {
        panel.classList.remove('sa-open'); fab.style.display = '';
        cancelCapture();
        stopSpeaking();
    }

    // MediaRecorder captures audio only; all speech processing is same-origin.
    const VOICE_URL = '/api/assistant/voice/';
    const MIME_TYPES = ['audio/webm;codecs=opus', 'audio/ogg;codecs=opus', 'audio/mp4'];
    let voiceStatus, voiceStatusPromise, micBtn, capture, playback;
    let readReplies = false;

    function loadVoiceStatus() {
        if (!voiceStatusPromise) {
            voiceStatusPromise = api('GET', VOICE_URL + 'status').then(result => {
                voiceStatus = result;
                return result;
            }).finally(() => { voiceStatusPromise = null; });
        }
        return voiceStatusPromise;
    }

    function voiceNotice(text) {
        body.appendChild(el('div', 'sa-typing', text));
        scrollDown();
    }

    function micState(state) {
        micBtn.dataset.state = state;
        micBtn.textContent = state === 'recording' ? '■' : '🎙';
        const label = { idle: 'Record a voice message', starting: 'Waiting for microphone', recording: 'Stop recording', transcribing: 'Transcribing locally' }[state];
        micBtn.title = label;
        micBtn.setAttribute('aria-label', label);
        micBtn.setAttribute('aria-pressed', String(state === 'recording'));
        micBtn.disabled = state === 'starting' || state === 'transcribing';
    }

    function releaseCapture(job) {
        clearTimeout(job.timer);
        job.stream?.getTracks().forEach(track => track.stop());
    }

    function cancelCapture() {
        if (!capture) return;
        const job = capture;
        capture = null;
        job.controller.abort();
        if (job.rec?.state === 'recording') job.rec.stop();
        releaseCapture(job);
        micState('idle');
    }

    async function transcribe(job) {
        releaseCapture(job);
        if (job !== capture) return;
        micState('transcribing');
        voiceNotice('Transcribing on the Spendly host…');
        try {
            const payload = new Blob(job.chunks, { type: job.type });
            if (!payload.size) throw new Error('No audio was recorded.');
            if (payload.size > 2 * 1024 * 1024) throw new Error('That recording was too large. Try a shorter one.');
            const res = await fetch(VOICE_URL + 'transcribe', {
                method: 'POST', body: payload, signal: job.controller.signal,
            });
            const data = await res.json();
            if (!res.ok) throw new Error(data.error || 'Local transcription failed.');
            if (job !== capture) return;
            input.value = ((input.value.trim() ? input.value.trim() + ' ' : '') + data.transcript).slice(0, input.maxLength);
            voiceNotice('Check or edit the transcript, then press Send.');
            input.focus();
        } catch (err) {
            if (job === capture) voiceNotice((err.message || 'Local transcription failed.') + ' You can still type.');
        } finally {
            if (job === capture) cancelCapture();
        }
    }

    async function toggleMic() {
        if (capture?.rec?.state === 'recording') { capture.rec.stop(); micState('transcribing'); return; }
        if (capture || busy) return;
        const job = { controller: new AbortController(), chunks: [] };
        capture = job;
        micState('starting');
        try {
            const status = voiceStatus || await loadVoiceStatus();
            if (job !== capture) return;
            if (!status.transcribe) throw new Error('Local transcription is not installed on this host.');
            if (!window.isSecureContext || !navigator.mediaDevices?.getUserMedia || !window.MediaRecorder) {
                throw new Error('Recording requires a supported browser on localhost or HTTPS.');
            }
            const type = MIME_TYPES.find(type => MediaRecorder.isTypeSupported(type));
            if (!type) throw new Error('This browser has no supported audio recording format.');
            stopSpeaking();
            job.stream = await navigator.mediaDevices.getUserMedia({ audio: true });
            if (job !== capture) { releaseCapture(job); return; }
            job.rec = new MediaRecorder(job.stream, { mimeType: type, audioBitsPerSecond: 32000 });
            job.type = (job.rec.mimeType || type).split(';')[0];
            job.rec.ondataavailable = event => { if (job === capture && event.data.size) job.chunks.push(event.data); };
            job.rec.onerror = () => {
                if (job !== capture) return;
                cancelCapture();
                voiceNotice('Recording stopped unexpectedly. You can still type.');
            };
            job.rec.onstop = () => transcribe(job);
            job.rec.start();
            job.timer = setTimeout(() => {
                if (job !== capture || job.rec.state !== 'recording') return;
                job.rec.stop();
                micState('transcribing');
            }, 15000);
            micState('recording');
            voiceNotice('Recording for up to 15 seconds. Tap Stop when you finish.');
        } catch (err) {
            if (job !== capture) return;
            cancelCapture();
            const message = err.name === 'NotAllowedError' ? 'Microphone access was blocked.' : err.message;
            voiceNotice((message || 'Could not start recording.') + ' You can still type.');
        }
    }

    function stopSpeaking() {
        if (!playback) return;
        const job = playback;
        playback = null;
        job.controller.abort();
        job.audio?.pause();
        job.audio?.remove();
        if (job.url) URL.revokeObjectURL(job.url);
    }

    async function speak(text, container) {
        if (!readReplies || !text || !panel.classList.contains('sa-open')) return;
        stopSpeaking();
        const job = { controller: new AbortController() };
        playback = job;
        try {
            const res = await fetch(VOICE_URL + 'speak', {
                method: 'POST', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ text: Array.from(text).slice(0, 1000).join('') }), signal: job.controller.signal,
            });
            if (!res.ok) throw new Error((await res.json()).error || 'Local playback failed.');
            const audio = await res.blob();
            if (job !== playback) return;
            job.url = URL.createObjectURL(audio);
            job.audio = el('audio', 'sa-audio');
            job.audio.controls = true;
            job.audio.setAttribute('aria-label', 'Play spoken reply');
            job.audio.src = job.url;
            container.appendChild(job.audio);
            scrollDown();
            // If the browser blocks autoplay, the visible Play control still works.
            await job.audio.play().catch(() => {});
        } catch (err) {
            if (job === playback) {
                stopSpeaking();
                voiceNotice(err.message || 'Local playback failed.');
            }
        }
    }

    async function renderVoiceSettings(container) {
        container.appendChild(el('div', 'sa-section', 'Local voice'));
        const status = el('div', 'sa-sub', 'Checking voice engines…');
        container.appendChild(status);
        try {
            const caps = await loadVoiceStatus();
            status.textContent = 'Transcription: ' + (caps.transcribe ? 'configured' : 'not installed') +
                ' · Spoken replies: ' + (caps.speak ? 'configured' : 'not installed') + '. English only.';
            if (!caps.speak) return;
            const label = el('label', 'sa-check');
            const checkbox = el('input');
            checkbox.type = 'checkbox';
            checkbox.checked = readReplies;
            checkbox.addEventListener('change', () => {
                readReplies = checkbox.checked;
                if (!readReplies) stopSpeaking();
            });
            label.append(checkbox, el('span', null, 'Read replies aloud on this device'));
            container.appendChild(label);
        } catch (err) {
            status.textContent = 'Could not check local voice. You can still type.';
        }
    }

    let manageView, chatFoot;

    async function api(method, url, payload) {
        const res = await fetch(url, {
            method,
            headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
            body: payload ? JSON.stringify(payload) : undefined,
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || 'Something went wrong');
        return data;
    }

    function showManage(on) {
        manageView.style.display = on ? 'flex' : 'none';
        body.style.display = on ? 'none' : 'flex';
        chatFoot.style.display = on ? 'none' : 'flex';
        if (on) { cancelCapture(); stopSpeaking(); renderManage(); }
        else input.focus();
    }

    async function renderManage() {
        manageView.replaceChildren(el('div', 'sa-sub', 'Loading…'));
        let mems;
        try {
            mems = await api('GET', '/api/assistant/memories');
        } catch (err) {
            manageView.replaceChildren(el('div', 'sa-msg sa-err', err.message));
            return;
        }
        const status = el('div', 'sa-sub');
        manageView.replaceChildren(el('div', 'sa-sub', 'The local assistant currently replies in English.'), status);

        const voicePanel = el('div', 'sa-manage-group');
        manageView.appendChild(voicePanel);
        renderVoiceSettings(voicePanel);

        // Memories
        manageView.appendChild(el('div', 'sa-section', 'Saved notes (' + mems.memories.length + '/' + mems.limit + ')'));
        manageView.appendChild(el('div', 'sa-sub', "Notes are stored locally and editable. They are not used to personalize replies in local mode."));
        const list = el('div', 'sa-mem-list');
        if (!mems.memories.length) list.appendChild(el('div', 'sa-sub', 'Nothing saved yet.'));
        mems.memories.forEach(m => list.appendChild(memoryRow(m)));
        manageView.appendChild(list);

        // Add
        const addRow = el('form', 'sa-mem-add');
        const addInput = el('input', 'sa-input');
        addInput.maxLength = 300;
        addInput.placeholder = 'e.g. I prefer short answers';
        addInput.setAttribute('aria-label', 'New memory');
        const addBtn = el('button', 'sa-btn sa-btn-primary', 'Add');
        addBtn.type = 'submit';
        addRow.addEventListener('submit', async e => {
            e.preventDefault();
            try {
                await api('POST', '/api/assistant/memories', { content: addInput.value, kind: 'preference' });
                renderManage();
            } catch (err) { status.textContent = err.message; }
        });
        addRow.append(addInput, addBtn);
        manageView.appendChild(addRow);

        if (mems.memories.length) {
            const clearAll = el('button', 'sa-btn sa-btn-ghost', 'Delete all memories');
            clearAll.type = 'button';
            clearAll.addEventListener('click', async () => {
                if (!window.confirm('Delete everything the assistant remembers? This can\'t be undone.')) return;
                try { await api('DELETE', '/api/assistant/memories'); renderManage(); } catch (err) { status.textContent = err.message; }
            });
            manageView.appendChild(clearAll);
        }
    }

    function memoryRow(m) {
        const row = el('div', 'sa-mem');
        const text = el('div', 'sa-mem-text', m.content);
        const meta = el('div', 'sa-sub', m.kind + ' · ' + m.updated_at);
        const btns = el('div', 'sa-mem-btns');
        const edit = el('button', 'sa-icon-btn', '');
        const del = el('button', 'sa-icon-btn', '');
        edit.innerHTML = '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M17 3a2.85 2.83 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5Z"/></svg>';
        del.innerHTML = '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 6h18"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6"/><path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/></svg>';
        edit.type = del.type = 'button';
        edit.setAttribute('aria-label', 'Edit memory');
        del.setAttribute('aria-label', 'Delete memory');
        del.addEventListener('click', async () => {
            try { await api('DELETE', '/api/assistant/memories/' + m.id); renderManage(); }
            catch (err) { meta.textContent = err.message; }
        });
        edit.addEventListener('click', () => {
            const box = el('input', 'sa-input');
            box.value = m.content;
            box.maxLength = 300;
            box.setAttribute('aria-label', 'Edit memory');
            const save = el('button', 'sa-btn sa-btn-primary', 'Save');
            const cancel = el('button', 'sa-btn sa-btn-ghost', 'Cancel');
            save.type = cancel.type = 'button';
            save.addEventListener('click', async () => {
                try { await api('PUT', '/api/assistant/memories/' + m.id, { content: box.value, kind: m.kind }); renderManage(); }
                catch (err) { meta.textContent = err.message; }
            });
            cancel.addEventListener('click', () => row.replaceWith(memoryRow(m)));
            row.replaceChildren(box, el('div', 'sa-card-actions'));
            row.lastChild.append(save, cancel, meta);
            box.focus();
        });
        btns.append(edit, del);
        const left = el('div');
        left.style.flex = '1';
        left.append(text, meta);
        row.append(left, btns);
        return row;
    }

    function build() {
        document.head.appendChild(el('style', null, css + `
    .sa-manage{flex:1;overflow-y:auto;padding:12px 14px;display:none;flex-direction:column;gap:8px}
    .sa-section{font-weight:700;font-size:12px;margin-top:6px}
    .sa-select{flex:none;width:100%}
    .sa-mem-list{display:flex;flex-direction:column;gap:6px}
    .sa-mem{display:flex;gap:8px;align-items:flex-start;border:1px solid #e2e8f0;border-radius:12px;padding:8px 10px}
    .sa-mem-text{white-space:pre-wrap;word-wrap:break-word}
    .sa-mem-btns{display:flex;gap:2px}
    .sa-mem-add{display:flex;gap:8px}
    .sa-manage-group{display:flex;flex-direction:column;gap:8px}
    .sa-voice-row{display:flex;gap:8px;align-items:center}
    .sa-voice-row .sa-select{flex:1;width:auto;min-width:0}
    .sa-voice-row .sa-btn{flex:none;white-space:nowrap}
    .sa-check{display:flex;align-items:center;gap:6px;cursor:pointer}
    .sa-mic{padding:6px 10px}
    .sa-mic-on{background:#e11d48;border-color:#e11d48;color:#fff}
    html.dark .sa-mem{border-color:#334155}`));

        fab = el('button', 'sa-fab', '');
        fab.innerHTML = '<svg xmlns="http://www.w3.org/2000/svg" width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 2l2.4 7.6L22 12l-7.6 2.4L12 22l-2.4-7.6L2 12l7.6-2.4Z"/></svg>';
        fab.type = 'button';
        fab.title = 'Ask Spendly Assistant';
        fab.setAttribute('aria-label', 'Open Spendly Assistant');
        fab.addEventListener('click', open);

        panel = el('div', 'sa-panel');
        panel.setAttribute('role', 'dialog');
        panel.setAttribute('aria-label', 'Spendly Assistant');

        const head = el('div', 'sa-head');
        const titles = el('div');
        titles.append(el('div', 'sa-title', 'Spendly Assistant'), el('div', 'sa-sub', 'Answers from your own data'));
        const actions = el('div');
        const clearBtn = el('button', 'sa-icon-btn', '⟲');
        clearBtn.type = 'button';
        clearBtn.title = 'New conversation';
        clearBtn.setAttribute('aria-label', 'New conversation');
        clearBtn.addEventListener('click', () => { history = []; saveHistory(); stopSpeaking(); renderAll(); showManage(false); });
        const closeBtn = el('button', 'sa-icon-btn', '×');
        closeBtn.type = 'button';
        closeBtn.setAttribute('aria-label', 'Close assistant');
        closeBtn.addEventListener('click', close);
        const memBtn = el('button', 'sa-icon-btn', '');
        memBtn.innerHTML = '<svg xmlns="http://www.w3.org/2000/svg" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h0a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h0a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v0a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/></svg>';
        memBtn.type = 'button';
        memBtn.title = 'Local voice & saved notes';
        memBtn.setAttribute('aria-label', 'Local voice & saved notes');
        memBtn.addEventListener('click', () => showManage(manageView.style.display !== 'flex'));
        actions.append(memBtn, clearBtn, closeBtn);
        head.append(titles, actions);

        body = el('div', 'sa-body');
        body.setAttribute('aria-live', 'polite');

        const foot = el('form', 'sa-foot');
        input = el('textarea', 'sa-input');
        input.rows = 1;
        input.maxLength = 1000;
        input.placeholder = 'Ask about your money…';
        input.setAttribute('aria-label', 'Message');
        input.addEventListener('keydown', e => {
            if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); send(input.value); }
        });
        sendBtn = el('button', 'sa-btn sa-btn-primary', 'Send');
        sendBtn.type = 'submit';
        foot.addEventListener('submit', e => { e.preventDefault(); send(input.value); });
        micBtn = el('button', 'sa-btn sa-btn-ghost sa-mic');
        micBtn.type = 'button';
        micState('idle');
        micBtn.addEventListener('click', toggleMic);
        foot.append(input, micBtn, sendBtn);
        chatFoot = foot;
        manageView = el('div', 'sa-manage');

        panel.append(head, body, manageView, foot);
        document.body.append(fab, panel);
        window.addEventListener('pagehide', () => { cancelCapture(); stopSpeaking(); });
        document.addEventListener('keydown', e => {
            if (e.key === 'Escape' && panel.classList.contains('sa-open')) close();
        });
        renderAll();
    }

    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', build);
    else build();
})();
