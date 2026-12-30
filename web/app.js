'use strict';
// takes: the web page. Plain DOM, no build step.

const $ = (s) => document.querySelector(s);
function h(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'class') e.className = v;
    else if (k === 'value') e.value = v;
    else if (k === 'checked' || k === 'selected' || k === 'disabled' || k === 'hidden') e[k] = !!v;
    else e.setAttribute(k, v);
  }
  for (const kid of kids.flat(Infinity)) if (kid != null && kid !== false) e.append(kid.nodeType ? kid : String(kid));
  return e;
}
async function api(method, path, body) {
  const opt = { method, headers: { 'X-Takes': '1' } };
  if (body instanceof FormData) opt.body = body;
  else if (body !== undefined) { opt.body = JSON.stringify(body); opt.headers['Content-Type'] = 'application/json'; }
  const r = await fetch(path, opt);
  const data = await r.json().catch(() => ({ error: r.statusText }));
  if (!r.ok) throw new Error(data.error || r.statusText);
  return data;
}
let toastTimer;
function toast(msg, bad) {
  const t = $('#toast');
  t.textContent = msg; t.className = bad ? 'err' : ''; t.hidden = false;
  clearTimeout(toastTimer); toastTimer = setTimeout(() => (t.hidden = true), bad ? 7000 : 2500);
}
// ask shows the app's own yes/no dialog (the browser's confirm() can be suppressed, and looks foreign).
function ask(text, ok = 'Delete') {
  return new Promise((done) => {
    const close = (v) => { document.removeEventListener('keydown', key); box.remove(); done(v); };
    const key = (e) => { if (e.key === 'Escape') close(false); };
    const yes = h('button', { class: 'btn bad', onclick: () => close(true) }, ok);
    const box = h('div', { class: 'modal', onclick: (e) => { if (e.target === box) close(false); } },
      h('div', { class: 'sheet', role: 'alertdialog', 'aria-modal': 'true' }, h('p', {}, text),
        h('div', { class: 'actions' }, h('button', { class: 'btn', onclick: () => close(false) }, 'Cancel'), yes)));
    document.addEventListener('keydown', key);
    document.body.append(box); yes.focus();
  });
}
const guard = (fn) => async (...a) => { try { await fn(...a); } catch (e) { toast(e.message, true); } };

const ICONS = {
  create: '<path d="M12 5v14M5 12h14"/>',
  library: '<rect x="3" y="3" width="7" height="9" rx="1.5"/><rect x="14" y="3" width="7" height="5" rx="1.5"/><rect x="14" y="12" width="7" height="9" rx="1.5"/><rect x="3" y="16" width="7" height="5" rx="1.5"/>',
  cast: '<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20c.6-3.6 3.2-5.5 6.5-5.5s5.900 1.900 6.500 5.500M16 4.800a3.500 3.500 0 010 6.400M18.500 14.800c1.700.8 2.700 2.500 3 5.200"/>',
  playbook: '<path d="M5 4h11a3 3 0 013 3v13H8a3 3 0 01-3-3zM5 17a3 3 0 013-3h11M9 8h6"/>',
  settings: '<path d="M4 7h10M18 7h2M4 17h2M10 17h10"/><circle cx="16" cy="7" r="2"/><circle cx="8" cy="17" r="2"/>',
  search: '<circle cx="11" cy="11" r="6.500"/><path d="M16 16l4.500 4.500"/>',
  film: '<rect x="3" y="4" width="18" height="16" rx="2.500"/><path d="M8 4v16M16 4v16M3 9h5M3 15h5M16 9h5M16 15h5"/>',
  person: '<circle cx="12" cy="8" r="3.500"/><path d="M5 20c.700-3.600 3.400-5.500 7-5.500s6.300 1.900 7 5.500"/>',
  star: '<path d="M12 3.500l2.600 5.400 5.900.800-4.300 4.100 1 5.900-5.200-2.800-5.200 2.800 1-5.900-4.300-4.100 5.900-.800z"/>',
  x: '<path d="M6 6l12 12M18 6L6 18"/>',
  down: '<path d="M12 4v11M7 11l5 5 5-5M5 20h14"/>',
  back: '<path d="M14 6l-6 6 6 6"/>',
};
function icon(name) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 24 24'); s.setAttribute('class', 'i'); s.innerHTML = ICONS[name];
  return s;
}

const state = { items: [], presets: [], counts: {} };
const draft = JSON.parse(localStorage.getItem('takes.draft') || 'null') || { scene: '', cast: [], quiet: false, preset: 0, count: 4, compare: 0, seed: '' };
const saveDraft = () => localStorage.setItem('takes.draft', JSON.stringify(draft));
const filter = Object.assign({ q: '', item: 0, show: '' }, JSON.parse(localStorage.getItem('takes.filter') || 'null'));
const saveFilter = () => localStorage.setItem('takes.filter', JSON.stringify(filter));
const kinds = { character: 'Characters', outfit: 'Outfits', voice: 'Voices' };
const byKind = (k) => state.items.filter((i) => i.kind === k);
const item = (id) => state.items.find((i) => i.id === id);
const still = (file) => `/media/takes/${file.replace(/\.mp4$/, '.png')}`;
const minutes = (s) => `${Math.round(s / 6) / 10} min`;
const link = (text, fn) => h('a', { href: '#', onclick: (e) => { e.preventDefault(); fn(); } }, text);
const head = (title, sub, ...right) => h('div', { class: 'head' }, h('h2', {}, title), sub && h('div', { class: 'dim', style: 'flex:1' }, sub), right);

async function refresh() {
  Object.assign(state, await api('GET', '/api/state'));
  showStatus();
}
function showStatus() {
  const c = state.counts;
  $('#status').textContent = c.running || c.queued ? [c.running && 'making 1', c.queued && `${c.queued} waiting`].filter(Boolean).join(' · ') : '';
}

const tabs = { create: ['New', viewCreate], library: ['Library', viewLibrary], cast: ['Cast', viewCast], playbook: ['Playbook', viewPlaybook], settings: ['Settings', viewSettings] };
let current = 'create', pollTimer;
// Every page has an address (#/library/7), so the browser's back and forward work inside the app.
const scrolls = {};
let shown = '', pushed = false;
function route() {
  const [n, a] = location.hash.replace(/^#\/?/, '').split('/');
  return tabs[n] ? [n, +a || undefined] : null;
}
window.addEventListener('scroll', () => { if (location.hash === shown) scrolls[shown] = window.scrollY; }, { passive: true });
async function render() {
  const [name, arg] = route() || ['create'];
  const fresh = pushed; pushed = false;
  current = name; clearInterval(pollTimer); localStorage.setItem('takes.tab', name);
  $('#tabs').replaceChildren(...Object.entries(tabs).map(([k, [label]]) => h('button', { class: k === name ? 'on' : '', onclick: () => go(k) }, icon(k), label)));
  const view = h('main', { id: 'view' });
  $('#view').replaceWith(view);
  shown = location.hash;
  if (fresh) { scrolls[shown] = 0; window.scrollTo(0, 0); }
  await guard(tabs[name][1])(view, arg);
  // coming back (or redrawing the same page) returns to where you were
  if (!fresh && location.hash === shown) window.scrollTo(0, scrolls[shown] || 0);
}
// go opens a page; replace swaps the current history entry (after deleting what it showed).
function go(name, arg, replace) {
  const to = '#/' + name + (arg ? '/' + arg : '');
  if (location.hash === to) return render();
  pushed = true;
  if (replace) location.replace(to); else location.hash = to;
}
window.addEventListener('hashchange', render);

// ---------- New scene ----------
// A preset's LoRAs; older presets carry a single one in lora / lora_strength.
function lorasOf(s) {
  return s.loras?.length ? s.loras : s.lora ? [{ name: s.lora, strength: s.lora_strength || 1 }] : [];
}
function settingsText(s) {
  return `${s.checkpoint.replace(/\.safetensors$/, '')}${lorasOf(s).map((l) => ' + ' + l.name.replace(/\.safetensors$/, '') + (l.strength !== 1 ? ' ×' + l.strength : '')).join('')}, ${s.steps} steps, ${s.width}×${s.height}, ${s.seconds} s${s.sparse ? ', sparse attention' : ''}`;
}
async function viewCreate(view) {
  await refresh();
  if (!state.presets.some((p) => p.id === draft.preset)) draft.preset = state.presets[0]?.id || 0;
  const castBox = h('div');
  const preview = h('pre', { class: 'prompt' });
  const info = h('div', { class: 'dim' });
  const select = (kind, value, onchange, none) => h('select', { onchange: (e) => onchange(+e.target.value) },
    none && h('option', { value: 0 }, none),
    byKind(kind).map((i) => h('option', { value: i.id, selected: i.id === value }, i.name)));
  let buildTimer;
  const rebuild = () => {
    saveDraft(); clearTimeout(buildTimer);
    buildTimer = setTimeout(async () => {
      try {
        const b = await api('POST', '/api/build', { scene: draft.scene, cast: draft.cast, quiet: !!draft.quiet });
        preview.textContent = b.prompt; info.className = 'dim';
        info.textContent = draft.quiet ? `${b.pictures} of 9 pictures go along, no voices` : `${b.pictures} of 9 pictures and ${b.audios} of 3 audio clips go along`;
      } catch (e) { info.className = 'err'; info.textContent = e.message; }
    }, 250);
  };
  const face = (id) => { const a = item(id)?.assets.find((a) => a.media === 'image'); return a ? h('img', { class: 'face', src: '/media/refs/' + a.file, alt: '' }) : h('div', { class: 'face' }, icon('person')); };
  const drawCast = () => {
    castBox.replaceChildren(...draft.cast.map((r, i) => h('div', { class: 'person' }, face(r.character),
      h('div', { class: 'picks' },
        h('div', {}, h('label', {}, 'Character'), select('character', r.character, (v) => { r.character = v; drawCast(); rebuild(); })),
        h('div', {}, h('label', {}, 'Outfit'), select('outfit', r.outfit, (v) => { r.outfit = v; rebuild(); }, 'as in the pictures')),
        draft.quiet ? null : h('div', {}, h('label', {}, 'Voice'), select('voice', r.voice, (v) => { r.voice = v; rebuild(); }, 'model chooses'))),
      h('button', { class: 'btn bad x', title: 'Remove', onclick: () => { draft.cast.splice(i, 1); drawCast(); rebuild(); } }, icon('x')))));
  };
  draft.cast = draft.cast.filter((r) => item(r.character));
  drawCast();
  const presetOptions = (value, none) => [none && h('option', { value: 0 }, none), state.presets.map((p) => h('option', { value: p.id, selected: p.id === value }, p.name))];
  const presetInfo = h('div', { class: 'dim', style: 'margin-top:6px' });
  const showPreset = () => { const p = state.presets.find((p) => p.id === draft.preset); presetInfo.textContent = p ? settingsText(p.settings) : ''; };
  showPreset();
  const counts = h('div', { class: 'stepper' });
  const drawCounts = () => counts.replaceChildren(...[1, 2, 4, 8, 16].map((n) => h('button', { class: 'chip' + (draft.count === n ? ' on' : ''), onclick: () => { draft.count = n; saveDraft(); drawCounts(); } }, n)));
  drawCounts();
  view.append(head('New scene', 'Pick who is in it, describe what happens, queue a few takes.'),
    h('div', { class: 'split' },
      h('div', {},
        h('div', { class: 'panel' }, h('h3', {}, 'Who is in it'), castBox,
          byKind('character').length
            ? h('button', { class: 'btn small', onclick: () => { draft.cast.push({ character: byKind('character')[0].id, outfit: 0, voice: 0 }); drawCast(); rebuild(); } }, icon('create'), 'Add a person')
            : h('div', { class: 'dim' }, 'No characters yet. Reference pictures and voices are uploaded under ', link('Cast', () => go('cast')), '. A scene also works without references.')),
        h('div', { class: 'panel' }, h('h3', {}, 'The scene'),
          h('textarea', { value: draft.scene, placeholder: 'Where it is, who holds the camera, what happens second by second, what is said, what it sounds like.', oninput: (e) => { draft.scene = e.target.value; rebuild(); } }),
          h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: !!draft.quiet, onchange: (e) => { draft.quiet = e.target.checked; drawCast(); rebuild(); } }), h('span', {}, h('b', {}, 'No talking'), h('span', { class: 'dim' }, ' · nobody speaks, only the sounds of the place'))))),
      h('div', { class: 'side' },
        h('div', { class: 'panel' }, h('h3', {}, 'Prompt as the model gets it'), preview, info),
        h('div', { class: 'panel' }, h('h3', {}, 'How to make it'),
          h('select', { onchange: (e) => { draft.preset = +e.target.value; saveDraft(); showPreset(); } }, presetOptions(draft.preset)), presetInfo,
          h('label', {}, 'How many takes'), counts,
          h('details', { style: 'margin-top:12px' }, h('summary', { class: 'dim', style: 'cursor:pointer' }, 'Compare settings, fix the seed'),
            h('label', {}, 'Also make every take with (same seeds, to compare)'), h('select', { onchange: (e) => { draft.compare = +e.target.value; saveDraft(); } }, presetOptions(draft.compare, 'nothing else')),
            h('label', {}, 'Seed (empty = random)'), h('input', { type: 'number', value: draft.seed, oninput: (e) => { draft.seed = e.target.value; saveDraft(); } })),
          h('button', { class: 'btn main big', style: 'margin-top:16px', onclick: guard(async () => {
            const made = await api('POST', '/api/takes', { scene: draft.scene, cast: draft.cast, quiet: !!draft.quiet, preset: draft.preset, count: draft.count || 1,
              seed: draft.seed ? +draft.seed : 0, compare: draft.compare && draft.compare !== draft.preset ? [draft.compare] : [] });
            toast(`${made.length} take${made.length === 1 ? '' : 's'} queued`); go('library');
          }) }, icon('film'), 'Queue takes')))));
  rebuild();
}

// ---------- Library ----------
const postTags = (p) => p ? [p.upscale && (p.scale === 1.5 ? '1.5×' : '2×'), p.smooth && '48 fps', p.grade && 'graded'].filter(Boolean) : [];
function takeCard(t) {
  const body = t.status === 'done'
    ? h('img', { src: still(t.file), loading: 'lazy', alt: '', onerror: (e) => e.target.replaceWith(h('video', { src: `/media/takes/${t.file}#t=0.5`, preload: 'metadata', muted: '', playsinline: '' })) })
    : h('div', { class: 'ph ' + t.status + (t.status === 'failed' ? ' err' : '') }, icon('film'), t.status === 'queued' ? 'waiting' : t.status === 'running' ? 'being made…' : 'failed');
  return h('div', { class: 'card' + (t.rating < 0 ? ' no' : ''), onclick: () => go('library', t.id) }, body,
    h('div', { class: 'tags' }, postTags(t.post).map((x) => h('span', { class: 'tag' }, x)), t.compare && !t.post && h('span', { class: 'tag' }, t.label),
      t.rating > 0 && h('span', { class: 'tag star' }, '★')),
    h('div', { class: 'meta' }, h('b', {}, t.people || 'No cast'), h('span', {}, `#${t.id} · ${t.settings.seconds} s${t.gen_seconds ? ' · ' + minutes(t.gen_seconds) : ''}`)));
}
async function viewLibrary(view, id) {
  if (id) return viewTake(view, id);
  await refresh();
  if (filter.item && !item(filter.item)) filter.item = 0;
  const grid = h('div', { class: 'grid' });
  const more = h('div', { style: 'margin-top:16px' });
  const total = h('span', {}), retryAll = h('div', { style: 'margin:0 0 12px' });
  let count = 0;
  const load = guard(async (reset) => {
    if (reset) { count = 0; saveFilter(); }
    const p = new URLSearchParams({ q: filter.q, limit: 60, offset: count });
    if (filter.item) p.set('item', filter.item);
    if (filter.show === 'keep') p.set('rating', 1); else if (filter.show === 'open') p.set('rating', 0); else if (filter.show) p.set('status', filter.show);
    const r = await api('GET', '/api/takes?' + p);
    state.counts = r.counts; showStatus();
    if (reset) grid.replaceChildren();
    grid.append(...r.takes.map(takeCard));
    count += r.takes.length;
    more.replaceChildren(r.takes.length === 60 ? h('button', { class: 'btn', onclick: () => load(false) }, 'Show more')
      : (count ? '' : h('div', { class: 'empty' }, icon('film'), h('b', {}, 'Nothing here yet'), filter.q || filter.item || filter.show ? 'No take matches this.' : ['Queue the first one under ', link('New', () => go('create')), '.'])));
  });
  const chips = h('div', { class: 'chips' });
  const drawChips = () => chips.replaceChildren(...[['', 'All'], ['keep', '★ Keepers'], ['open', 'Not rejected'], ['queued', 'Waiting'], ['failed', 'Failed']].map(([v, l]) =>
    h('button', { class: 'chip' + (filter.show === v ? ' on' : ''), onclick: () => { filter.show = v; drawChips(); load(true); } }, l)));
  drawChips();
  let typing;
  view.append(head('Library', total),
    h('div', { class: 'bar' },
      h('div', { class: 'search' }, icon('search'), h('input', { value: filter.q, placeholder: 'Search scenes, names, notes', oninput: (e) => { filter.q = e.target.value; clearTimeout(typing); typing = setTimeout(() => load(true), 300); } })),
      h('select', { onchange: (e) => { filter.item = +e.target.value; load(true); } }, h('option', { value: 0 }, 'With anyone'),
        Object.entries(kinds).map(([k, label]) => h('optgroup', { label }, byKind(k).map((i) => h('option', { value: i.id, selected: i.id === filter.item }, i.name))))),
      chips),
    retryAll, grid, more);
  await load(true);
  const c = state.counts; total.textContent = `${c.done || 0} finished${c.failed ? `, ${c.failed} failed` : ''}`;
  if (c.failed) retryAll.replaceChildren(h('button', { class: 'btn small', onclick: guard(async () => { const r = await api('POST', '/api/takes/retry'); toast(`${r.retried} back in the queue`); render(); }) }, `Try the ${c.failed} failed ${c.failed === 1 ? 'take' : 'takes'} again`));
  pollTimer = setInterval(() => { if (state.counts.running || state.counts.queued) load(true); }, 8000);
}
async function viewTake(view, id) {
  const t = await api('GET', '/api/takes/' + id);
  const names = (r) => [item(r.character)?.name || 'deleted character', r.outfit && ('wearing ' + (item(r.outfit)?.name || 'a deleted outfit')), !t.quiet && r.voice && ('voice ' + (item(r.voice)?.name || 'deleted'))].filter(Boolean).join(', ');
  const rate = (v) => guard(async () => { await api('POST', `/api/takes/${id}/rate`, { rating: t.rating === v ? 0 : v }); go('library', id); });
  const note = h('input', { value: t.note, placeholder: 'Note on this take' });
  const done = t.status === 'done', post = t.post || {};
  const stage = h('div', { class: 'stage' }, done
    ? h('video', { src: `/media/takes/${t.file}`, poster: still(t.file), style: `aspect-ratio:${t.settings.width}/${t.settings.height}`, controls: '', loop: '', playsinline: '', autoplay: '' })
    : h('div', { class: 'wait' + (t.status === 'failed' ? ' err' : '') }, t.status === 'failed' ? t.error : t.status === 'running' ? 'Being made…' : 'Waiting in the queue.'));

  // Rework: a second pass over the finished clip.
  const want = { scale: 0, smooth: false, grade: false };
  const tools = h('div', { class: 'tools' });
  const start = h('button', { class: 'btn main', style: 'margin-top:10px', disabled: true, onclick: guard(async () => {
    const n = await api('POST', `/api/takes/${id}/post`, { upscale: !!want.scale, scale: want.scale, smooth: want.smooth, grade: want.grade }); toast('Rework queued'); go('library', n.id);
  }) }, 'Make this version');
  const size = (by) => `${Math.max(32, Math.round(t.settings.width * by / 32) * 32)}×${Math.max(32, Math.round(t.settings.height * by / 32) * 32)}`;
  const drawTools = () => {
    const tool = (on, off, title, sub, flip) => h('button', { class: 'tool' + (on ? ' on' : ''), disabled: !!off, onclick: () => { flip(); drawTools(); } }, h('b', {}, title), h('span', {}, off || sub));
    tools.replaceChildren(
      tool(want.scale === 1.5, t.post && 'from the original take only', '1.5× size', `${size(1.5)}, the quick one`, () => (want.scale = want.scale === 1.5 ? 0 : 1.5)),
      tool(want.scale === 2, t.post && 'from the original take only', '2× size', `${size(2)}, for keepers`, () => (want.scale = want.scale === 2 ? 0 : 2)),
      tool(want.smooth, post.smooth && 'already done', 'Smoother motion', '48 instead of 24 frames a second', () => (want.smooth = !want.smooth)),
      tool(want.grade, '', 'Colour grade', 'a little more contrast and bite', () => (want.grade = !want.grade)));
    start.disabled = !(want.scale || want.smooth || want.grade);
  };
  drawTools();

  view.append(h('button', { class: 'btn ghost', onclick: () => go('library') }, icon('back'), 'Library'),
    h('div', { class: 'detail', style: 'margin-top:8px' },
      h('div', {}, stage,
        h('div', { class: 'actions' },
          h('button', { class: 'btn' + (t.rating > 0 ? ' on' : ''), onclick: rate(1) }, icon('star'), 'Keeper'),
          h('button', { class: 'btn' + (t.rating < 0 ? ' on no' : ''), onclick: rate(-1) }, icon('x'), 'Reject'),
          t.file && h('a', { class: 'btn', href: `/media/takes/${t.file}`, download: t.file }, icon('down'), 'Save'),
          t.status === 'failed' && h('button', { class: 'btn main', onclick: guard(async () => { await api('POST', `/api/takes/${id}/retry`); toast('Back in the queue'); render(); }) }, 'Try again')),
        h('div', { class: 'row', style: 'margin-top:10px' }, note, h('button', { class: 'btn fit', onclick: guard(async () => { await api('POST', `/api/takes/${id}/rate`, { rating: t.rating, note: note.value }); toast('Saved'); }) }, 'Save note'))),
      h('div', {},
        h('div', { class: 'head', style: 'margin-bottom:10px' }, h('h2', {}, `Take #${t.id}`), h('div', { class: 'dim' }, t.people || 'no cast')),
        h('div', { class: 'facts' }, postTags(t.post).map((x) => h('span', { class: 'tag hot' }, x)), t.quiet && h('span', { class: 'tag' }, 'no talking'),
          h('span', { class: 'tag' }, t.created.replace('T', ' ').slice(0, 16) + ' UTC'), t.gen_seconds && h('span', { class: 'tag' }, 'made in ' + minutes(t.gen_seconds)), h('span', { class: 'tag' }, 'seed ' + t.seed)),
        post.note && h('div', { class: 'dim', style: 'margin-top:8px' }, post.note[0].toUpperCase() + post.note.slice(1) + '.'),
        t.parent ? h('div', { class: 'dim', style: 'margin-top:8px' }, 'A reworked version of ', link(`take #${t.parent}`, () => go('library', t.parent)), '.') : null,
        done && h('div', { class: 'panel', style: 'margin-top:16px' }, h('h3', {}, 'Rework'), tools,
          h('div', { class: 'row', style: 'align-items:center' }, start, h('div', { class: 'dim', style: 'flex:3 1 200px; margin-top:10px' }, 'Makes a new take next to this one. A bigger size makes the take again with the same seed and adds a detail pass: much sharper, small details can shift, and it takes a few minutes longer than the take itself.'))),
        h('h3', {}, 'Cast'), t.cast.length ? t.cast.map((r) => h('div', {}, names(r))) : h('div', { class: 'dim' }, 'no references'),
        h('h3', {}, 'Settings'), h('div', {}, (t.label ? t.label + ': ' : '') + settingsText(t.settings)),
        h('h3', {}, 'Prompt'), h('pre', { class: 'prompt' }, t.prompt),
        h('div', { class: 'row', style: 'margin-top:16px' },
          !t.post && h('button', { class: 'btn fit', onclick: guard(async () => { await api('POST', `/api/takes/${id}/again`, { count: 4 }); toast('4 more takes queued'); go('library'); }) }, '4 more takes of this'),
          h('button', { class: 'btn fit', onclick: () => { Object.assign(draft, { scene: t.scene, quiet: !!t.quiet, cast: t.cast.map((r) => ({ character: r.character, outfit: r.outfit || 0, voice: r.voice || 0 })) }); saveDraft(); go('create'); } }, 'Change the scene'),
          h('button', { class: 'btn bad fit', onclick: guard(async () => { if (!await ask('Delete this take and its video?')) return; await api('DELETE', '/api/takes/' + id); go('library', 0, true); }) }, 'Delete')))));
  if (t.compare) {
    const r = await api('GET', '/api/takes?compare=' + encodeURIComponent(t.compare));
    const pair = r.takes.reverse();
    const verdict = h('input', { placeholder: 'e.g. no visible difference, sparse is faster' });
    view.append(h('div', { class: 'panel', style: 'margin-top:20px' }, h('h3', {}, 'Same seed, different settings'),
      h('div', { class: 'pair' }, pair.map((p) => h('div', {}, p.file ? h('video', { src: `/media/takes/${p.file}`, poster: still(p.file), style: `aspect-ratio:${p.settings.width}/${p.settings.height}`, controls: '', loop: '', muted: '', playsinline: '' }) : h('div', { class: 'dim' }, p.status),
        h('div', { class: 'dim' }, `#${p.id} ${p.label}${p.gen_seconds ? ' · ' + minutes(p.gen_seconds) : ''}`)))),
      h('label', {}, 'What did you see?'), h('div', { class: 'row' }, verdict, h('button', { class: 'btn fit', onclick: guard(async () => {
        if (!verdict.value.trim()) return;
        await api('POST', '/api/notes', { title: 'Compared: ' + pair.map((p) => p.label).join(' vs. '), body: `${verdict.value.trim()}\n\nTakes ${pair.map((p) => '#' + p.id).join(', ')}, seed ${t.seed}.`, tags: 'comparison', enabled: true });
        toast('Added to the playbook'); verdict.value = '';
      }) }, 'Add to the playbook'))));
  }
  if (t.status === 'queued' || t.status === 'running') pollTimer = setInterval(async () => { const n = await api('GET', '/api/takes/' + id).catch(() => null); if (n && n.status !== t.status) go('library', id); }, 6000);
}

// ---------- Cast ----------
const castView = Object.assign({ kind: 'character', q: '' }, JSON.parse(localStorage.getItem('takes.cast') || 'null'));
async function viewCast(view, id) {
  await refresh();
  if (id) return viewCastItem(view, id);
  if (!kinds[castView.kind]) castView.kind = 'character';
  const list = h('div');
  const name = h('input', {});
  const add = guard(async () => { const it = await api('POST', '/api/items', { kind: castView.kind, name: name.value }); go('cast', it.id); });
  name.addEventListener('keydown', (e) => { if (e.key === 'Enter') add(); });
  let playing;
  const draw = () => {
    localStorage.setItem('takes.cast', JSON.stringify(castView));
    const kind = castView.kind, audio = kind === 'voice', q = castView.q.trim().toLowerCase();
    name.placeholder = audio ? 'Name of a new voice' : `Name of a new ${kind}`;
    const items = byKind(kind).filter((i) => !q || (i.name + ' ' + i.description).toLowerCase().includes(q));
    if (!items.length) return list.replaceChildren(h('div', { class: 'empty' }, icon('cast'), h('b', {}, q ? 'Nothing matches' : `No ${kinds[kind].toLowerCase()} yet`), q ? '' : 'Name one below, then add its files.'));
    list.className = audio ? 'voices' : 'tiles';
    list.replaceChildren(...items.map((it) => {
      const a = it.assets[0];
      if (!audio) return h('div', { class: 'card tile', onclick: () => go('cast', it.id) },
        a ? h('img', { src: '/media/refs/' + a.file, loading: 'lazy', alt: '' }) : h('div', { class: 'ph' }, icon('person'), 'no picture'),
        it.assets.length > 1 && h('div', { class: 'tags' }, h('span', { class: 'tag' }, it.assets.length)),
        h('div', { class: 'meta' }, h('b', {}, it.name)));
      const el = a && h('audio', { src: '/media/refs/' + a.file, preload: 'none' });
      const btn = h('button', { class: 'btn play', disabled: !a, title: 'Listen', onclick: (e) => {
        e.stopPropagation();
        if (playing && playing !== el) { playing.pause(); playing.currentTime = 0; }
        playing = el; if (el.paused) el.play(); else el.pause();
      } }, '▶');
      if (el) { el.onplay = () => (btn.textContent = '❚❚'); el.onpause = el.onended = () => (btn.textContent = '▶'); }
      return h('div', { class: 'voice', onclick: () => go('cast', it.id) }, btn, el,
        h('div', { class: 'who' }, h('b', {}, it.name), h('span', {}, it.description || (a ? '' : 'no audio yet'))), h('span', { class: 'dim' }, '›'));
    }));
  };
  const chips = h('div', { class: 'chips' });
  const drawChips = () => chips.replaceChildren(...Object.entries(kinds).map(([k, label]) =>
    h('button', { class: 'chip' + (castView.kind === k ? ' on' : ''), onclick: () => { castView.kind = k; drawChips(); draw(); } }, `${label} ${byKind(k).length}`)));
  drawChips(); draw();
  view.append(head('Cast', 'The people, clothes and voices your scenes can use.'),
    h('div', { class: 'bar' }, chips,
      h('div', { class: 'search' }, icon('search'), h('input', { value: castView.q, placeholder: 'Search', oninput: (e) => { castView.q = e.target.value; draw(); } }))),
    h('div', { class: 'row', style: 'max-width:460px; margin-bottom:16px' }, name, h('button', { class: 'btn fit', onclick: add }, icon('create'), 'Add')),
    list);
}
function viewCastItem(view, id) {
  const it = item(id);
  if (!it) { view.append(h('div', { class: 'empty' }, h('b', {}, 'This is gone'), link('Back to the cast', () => go('cast', 0, true)))); return; }
  const audio = it.kind === 'voice';
  const save = guard(async () => { await api('POST', '/api/items', { id: it.id, name: nameIn.value, description: desc.value }); toast('Saved'); });
  const nameIn = h('input', { value: it.name, onchange: save });
  const desc = h('textarea', { value: it.description, onchange: save, style: 'min-height:100px', placeholder: audio ? 'Where it is from, e.g. "street interview"' : 'Words the prompt should carry, e.g. "early thirties, freckles"' });
  const file = h('input', { type: 'file', multiple: '', accept: audio ? 'audio/*' : 'image/*', hidden: true, onchange: guard(async () => {
    const fd = new FormData(); for (const f of file.files) fd.append('file', f);
    await api('POST', `/api/items/${it.id}/assets`, fd); go('cast', it.id);
  }) });
  view.append(h('button', { class: 'btn ghost', onclick: () => go('cast') }, icon('back'), 'Cast'),
    h('div', { class: 'panel', style: 'margin-top:8px; max-width:720px' },
      h('h3', {}, kinds[it.kind].replace(/s$/, '')),
      h('label', { style: 'margin-top:0' }, 'Name'), nameIn,
      h('label', {}, 'Description (goes into the prompt)'), desc,
      h('label', {}, audio ? 'Audio clips' : 'Reference pictures'),
      h('div', { class: 'thumbs big' }, it.assets.map((a) => h('div', { class: 'thumb' },
        audio ? h('audio', { src: '/media/refs/' + a.file, controls: '' }) : h('img', { src: '/media/refs/' + a.file, loading: 'lazy', alt: '' }),
        h('button', { title: 'Remove', onclick: guard(async () => { await api('DELETE', '/api/assets/' + a.id); go('cast', it.id); }) }, '×'))),
        file, h('button', { class: 'add' + (audio ? ' wide' : ''), onclick: () => file.click() }, audio ? '+ Audio clip' : '+ Picture')),
      h('div', { class: 'row', style: 'margin-top:18px' },
        h('button', { class: 'btn fit', onclick: () => { filter.item = it.id; filter.q = ''; filter.show = ''; saveFilter(); go('library'); } }, 'Takes with this'),
        h('button', { class: 'btn bad fit', onclick: guard(async () => { if (!await ask(`Delete ${it.name} and its files? Takes made with it stay.`)) return; await api('DELETE', '/api/items/' + it.id); go('cast', 0, true); }) }, 'Delete'))));
}

// ---------- Playbook ----------
async function viewPlaybook(view) {
  const notes = await api('GET', '/api/notes');
  const title = h('input', { placeholder: 'What you learned, in a few words' }), body = h('textarea', { style: 'min-height:90px; margin-top:8px', placeholder: 'The details' });
  view.append(head('Playbook', 'What worked and what did not. An assistant connected over MCP reads the entries in use before it writes a scene.'),
    h('div', { class: 'panel' }, h('h3', {}, 'New entry'), title, body,
      h('button', { class: 'btn main', style: 'margin-top:12px', onclick: guard(async () => { await api('POST', '/api/notes', { title: title.value, body: body.value, enabled: true }); go('playbook'); }) }, 'Add to the playbook')),
    ...notes.map((n) => h('div', { class: 'panel' },
      h('div', { class: 'row', style: 'align-items:center' }, h('strong', { style: 'flex-grow:5; font-size:16px' }, n.title),
        h('label', { class: 'fit', style: 'margin:0' }, h('input', { type: 'checkbox', checked: n.enabled, onchange: guard(async (e) => { await api('POST', '/api/notes', { ...n, enabled: e.target.checked }); }) }), ' in use'),
        h('button', { class: 'btn bad small fit', onclick: guard(async () => { if (!await ask('Delete this entry?')) return; await api('DELETE', '/api/notes/' + n.id); go('playbook'); }) }, 'Delete')),
      h('pre', { class: 'prompt' }, n.body), h('div', { class: 'dim' }, n.created.slice(0, 10) + (n.tags ? ' · ' + n.tags : '')))));
}

// ---------- Settings ----------
async function viewSettings(view) {
  await refresh();
  // The page shows at once; the model list can take minutes when ComfyUI has to start first.
  const picks = [];
  const hint = h('div', { class: 'dim', style: 'margin:0 2px 12px' }, 'Loading the model list…');
  api('GET', '/api/models').then((models) => {
    Object.assign(known, models);
    for (const [sel, key] of picks) for (const m of models[key] || []) if (![...sel.options].some((o) => o.value === m)) sel.append(h('option', { value: m }, m));
    hint.remove();
  }).catch((e) => { hint.textContent = 'The model list could not be loaded: ' + e.message; });
  const models = { checkpoints: [], loras: [] }, known = { checkpoints: [], loras: [] }; // known: the list once it has arrived, for rows added later
  const form = (p) => {
    const s = { ...p.settings, loras: lorasOf(p.settings).map((l) => ({ ...l })), lora: '', lora_strength: 0 };
    const field = (label, key, type, extra) => h('div', {}, h('label', {}, label), h('input', { type, value: s[key], ...extra, oninput: (e) => (s[key] = type === 'number' ? +e.target.value : e.target.value) }));
    const pick = (label, key, list, none) => {
      const sel = h('select', { onchange: (e) => (s[key] = e.target.value) }, none && h('option', { value: '' }, none),
        [...new Set([s[key], ...list].filter(Boolean))].map((m) => h('option', { value: m, selected: m === s[key] }, m)));
      picks.push([sel, 'checkpoints']);
      return h('div', {}, h('label', {}, label), sel);
    };
    // LoRAs: any number, applied in order, each with its own strength.
    const loraBox = h('div', { class: 'loras' });
    const loraRow = (l) => {
      const sel = h('select', { 'aria-label': 'LoRA file', onchange: (e) => (l.name = e.target.value) }, h('option', { value: '' }, 'choose a file'),
        [...new Set([l.name, ...known.loras].filter(Boolean))].map((m) => h('option', { value: m, selected: m === l.name }, m)));
      picks.push([sel, 'loras']);
      const row = h('div', { class: 'lora' }, sel,
        h('input', { type: 'number', 'aria-label': 'Strength', title: 'Strength', value: l.strength, step: 0.05, min: 0.05, max: 2, oninput: (e) => (l.strength = +e.target.value) }),
        h('button', { class: 'btn fit', title: 'Remove this LoRA', 'aria-label': 'Remove this LoRA', onclick: () => { s.loras = s.loras.filter((x) => x !== l); row.remove(); } }, icon('x')));
      return row;
    };
    loraBox.append(...s.loras.map(loraRow));
    const addLora = h('button', { class: 'btn fit', onclick: () => { const l = { name: '', strength: 1 }; s.loras.push(l); loraBox.append(loraRow(l)); } }, icon('create'), ' Add a LoRA');
    const name = h('input', { value: p.name, placeholder: 'Name of the new preset' });
    return h('details', { class: 'panel' }, h('summary', {}, p.id ? h('div', {}, h('b', {}, p.name), h('div', { class: 'dim' }, settingsText(s))) : h('b', {}, '+ New preset')), h('label', {}, 'Name'), name,
      pick('Checkpoint', 'checkpoint', models.checkpoints),
      h('label', {}, 'LoRAs and their strength'), loraBox, h('div', {}, addLora),
      h('div', { class: 'row' }, field('Steps', 'steps', 'number'), field('Width', 'width', 'number', { step: 16 }), field('Height', 'height', 'number', { step: 16 }), field('Seconds', 'seconds', 'number', { step: 0.5 })),
      h('div', { class: 'row' }, field('Sampler', 'sampler', 'text'), field('Scheduler', 'scheduler', 'text'),
        h('div', {}, h('label', {}, 'Reference size'), h('select', { onchange: (e) => (s.ref_size = e.target.value) }, ['match', 'max'].map((v) => h('option', { value: v, selected: v === s.ref_size }, v === 'match' ? 'match the video (fast)' : 'full (slower, closer likeness)'))))),
      h('div', { class: 'row', style: 'align-items:center' }, h('label', { style: 'margin:22px 0 0' }, h('input', { type: 'checkbox', checked: s.sparse, onchange: (e) => (s.sparse = e.target.checked) }), ' Sparse attention (faster on long clips)'), field('Sparseness (tau)', 'tau', 'number', { step: 0.05 })),
      h('div', { class: 'row', style: 'margin-top:14px' },
        h('button', { class: 'btn main fit', onclick: guard(async () => { await api('POST', '/api/presets', { id: p.id, name: name.value, settings: { ...s, loras: s.loras.filter((l) => l.name) } }); toast('Saved'); go('settings'); }) }, p.id ? 'Save' : 'Add preset'),
        p.id ? h('button', { class: 'btn bad fit', onclick: guard(async () => { if (!await ask('Delete this preset?')) return; await api('DELETE', '/api/presets/' + p.id); go('settings'); }) }, 'Delete') : null));
  };
  const template = state.presets[0]?.settings || { checkpoint: models.checkpoints[0] || '', loras: [], steps: 8, sampler: 'res_multistep', scheduler: 'simple', width: 768, height: 1024, seconds: 5, sparse: true, tau: 1.3, ref_size: 'match' };
  view.append(head('Settings', 'Presets decide model, size, length and speed of a take.'), hint, ...state.presets.map(form), form({ id: 0, name: '', settings: template }));
}

if (!route()) history.replaceState(null, '', '#/' + (tabs[localStorage.getItem('takes.tab')] ? localStorage.getItem('takes.tab') : 'create'));
pushed = true; render();
