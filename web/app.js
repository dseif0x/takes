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
const guard = (fn) => async (...a) => { try { await fn(...a); } catch (e) { toast(e.message, true); } };

const state = { items: [], presets: [], counts: {} };
const draft = JSON.parse(localStorage.getItem('takes.draft') || 'null') || { scene: '', cast: [], preset: 0, count: 4, compare: 0, seed: '' };
const saveDraft = () => localStorage.setItem('takes.draft', JSON.stringify(draft));
const filter = { q: '', item: 0, rating: '', status: '' };
const kinds = { character: 'Characters', outfit: 'Outfits', voice: 'Voices' };
const byKind = (k) => state.items.filter((i) => i.kind === k);
const item = (id) => state.items.find((i) => i.id === id);

async function refresh() {
  Object.assign(state, await api('GET', '/api/state'));
  showStatus();
}
function showStatus() {
  const c = state.counts;
  $('#status').textContent = c.running || c.queued ? `${c.running ? 'making 1, ' : ''}${c.queued || 0} waiting` : '';
}

const tabs = { create: ['New scene', viewCreate], library: ['Library', viewLibrary], cast: ['Cast', viewCast], playbook: ['Playbook', viewPlaybook], settings: ['Settings', viewSettings] };
let current = 'create', pollTimer;
function go(name, arg) {
  current = name; clearInterval(pollTimer);
  $('#tabs').replaceChildren(...Object.entries(tabs).map(([k, [label]]) => h('button', { class: k === name ? 'on' : '', onclick: () => go(k) }, label)));
  const view = $('#view'); view.replaceChildren();
  guard(tabs[name][1])(view, arg);
}

// ---------- New scene ----------
function settingsText(s) {
  return `${s.checkpoint.replace(/\.safetensors$/, '')}${s.lora ? ' + LoRA' : ''}, ${s.steps} steps, ${s.width}×${s.height}, ${s.seconds} s${s.sparse ? ', sparse attention' : ''}`;
}
async function viewCreate(view) {
  await refresh();
  if (!state.presets.some((p) => p.id === draft.preset)) draft.preset = state.presets[0]?.id || 0;
  const castBox = h('div');
  const preview = h('pre', { class: 'prompt' });
  const info = h('div', { class: 'dim' });
  const select = (kind, value, onchange, none) => h('select', { onchange: (e) => onchange(+e.target.value) },
    none && h('option', { value: 0 }, none),
    byKind(kind).map((i) => h('option', { value: i.id, selected: i.id === value }, `${i.name} (${i.assets.length})`)));
  let buildTimer;
  const rebuild = () => {
    saveDraft(); clearTimeout(buildTimer);
    buildTimer = setTimeout(async () => {
      try {
        const b = await api('POST', '/api/build', { scene: draft.scene, cast: draft.cast });
        preview.textContent = b.prompt; info.className = 'dim';
        info.textContent = `${b.pictures} of 9 pictures, ${b.audios} of 3 audio clips attached`;
      } catch (e) { info.className = 'err'; info.textContent = e.message; }
    }, 250);
  };
  const drawCast = () => {
    castBox.replaceChildren(...draft.cast.map((r, i) => h('div', { class: 'row' },
      h('div', {}, h('label', {}, 'Character'), select('character', r.character, (v) => { r.character = v; rebuild(); })),
      h('div', {}, h('label', {}, 'Outfit'), select('outfit', r.outfit, (v) => { r.outfit = v; rebuild(); }, 'as in the pictures')),
      h('div', {}, h('label', {}, 'Voice'), select('voice', r.voice, (v) => { r.voice = v; rebuild(); }, 'let the model choose')),
      h('button', { class: 'btn bad fit', onclick: () => { draft.cast.splice(i, 1); drawCast(); rebuild(); } }, 'Remove'))));
  };
  draft.cast = draft.cast.filter((r) => item(r.character));
  drawCast();
  const presetOptions = (value, none) => [none && h('option', { value: 0 }, none), state.presets.map((p) => h('option', { value: p.id, selected: p.id === value }, p.name))];
  const presetInfo = h('div', { class: 'dim' });
  const showPreset = () => { const p = state.presets.find((p) => p.id === draft.preset); presetInfo.textContent = p ? settingsText(p.settings) : ''; };
  showPreset();
  view.append(
    h('div', { class: 'panel' },
      h('h2', { style: 'margin-top:0' }, 'Who is in it'),
      castBox,
      byKind('character').length
        ? h('button', { class: 'btn small', style: 'margin-top:10px', onclick: () => { draft.cast.push({ character: byKind('character')[0].id, outfit: 0, voice: 0 }); drawCast(); rebuild(); } }, '+ Add a person')
        : h('div', { class: 'dim' }, 'No characters yet. Reference pictures and voices are uploaded under ', h('a', { href: '#', style: 'color:var(--accent)', onclick: (e) => { e.preventDefault(); go('cast'); } }, 'Cast'), '. You can also write a scene without references.'),
      h('label', {}, 'Scene: where it is, who holds the camera, what happens second by second, what is said, what it sounds like'),
      h('textarea', { value: draft.scene, oninput: (e) => { draft.scene = e.target.value; rebuild(); } }),
      h('label', {}, 'Prompt as the model gets it'), preview, info),
    h('div', { class: 'panel' },
      h('label', { style: 'margin-top:0' }, 'Settings'), h('select', { onchange: (e) => { draft.preset = +e.target.value; saveDraft(); showPreset(); } }, presetOptions(draft.preset)), presetInfo,
      h('label', {}, 'Also make every take with (same seeds, to compare)'), h('select', { onchange: (e) => { draft.compare = +e.target.value; saveDraft(); } }, presetOptions(draft.compare, 'nothing else')),
      h('div', { class: 'row' },
        h('div', {}, h('label', {}, 'Takes'), h('input', { type: 'number', min: 1, max: 50, value: draft.count, oninput: (e) => { draft.count = +e.target.value; saveDraft(); } })),
        h('div', {}, h('label', {}, 'Seed (empty = random)'), h('input', { type: 'number', value: draft.seed, oninput: (e) => { draft.seed = e.target.value; saveDraft(); } }))),
      h('div', { style: 'margin-top:14px' }, h('button', { class: 'btn main', onclick: guard(async () => {
        const made = await api('POST', '/api/takes', { scene: draft.scene, cast: draft.cast, preset: draft.preset, count: draft.count || 1,
          seed: draft.seed ? +draft.seed : 0, compare: draft.compare && draft.compare !== draft.preset ? [draft.compare] : [] });
        toast(`${made.length} take${made.length === 1 ? '' : 's'} queued`); go('library');
      }) }, 'Queue takes'))));
  rebuild();
}

// ---------- Library ----------
function takeCard(t) {
  const badge = t.rating > 0 ? '★' : t.rating < 0 ? '✕' : '';
  const body = t.status === 'done'
    ? h('img', { src: `/media/takes/${t.file.replace(/\.mp4$/, '.png')}`, loading: 'lazy', alt: '', onerror: (e) => e.target.replaceWith(h('video', { src: `/media/takes/${t.file}#t=0.5`, preload: 'metadata', muted: '', playsinline: '' })) })
    : h('div', { class: 'ph' + (t.status === 'failed' ? ' err' : '') }, t.status === 'queued' ? 'waiting' : t.status === 'running' ? 'being made…' : 'failed');
  return h('div', { class: 'card', onclick: () => go('library', t.id) }, body, badge && h('div', { class: 'badge' }, badge),
    h('div', { class: 'meta' }, `#${t.id} ${t.people || 'no cast'}${t.compare ? ' · ' + t.label : ''}`));
}
async function viewLibrary(view, id) {
  if (id) return viewTake(view, id);
  await refresh();
  const grid = h('div', { class: 'grid' });
  const more = h('div', { style: 'margin-top:14px' });
  let shown = 0;
  const load = guard(async (reset) => {
    if (reset) shown = 0;
    const p = new URLSearchParams({ q: filter.q, limit: 60, offset: shown });
    if (filter.item) p.set('item', filter.item);
    if (filter.rating !== '') p.set('rating', filter.rating);
    if (filter.status) p.set('status', filter.status);
    const r = await api('GET', '/api/takes?' + p);
    state.counts = r.counts; showStatus();
    if (reset) grid.replaceChildren();
    grid.append(...r.takes.map(takeCard));
    shown += r.takes.length;
    more.replaceChildren(r.takes.length === 60 ? h('button', { class: 'btn', onclick: () => load(false) }, 'Show more') : (shown ? '' : h('div', { class: 'dim' }, 'Nothing here yet.')));
  });
  let typing;
  view.append(h('div', { class: 'panel row' },
    h('div', {}, h('label', {}, 'Search'), h('input', { value: filter.q, placeholder: 'words from the scene, names, notes', oninput: (e) => { filter.q = e.target.value; clearTimeout(typing); typing = setTimeout(() => load(true), 300); } })),
    h('div', {}, h('label', {}, 'With'), h('select', { onchange: (e) => { filter.item = +e.target.value; load(true); } }, h('option', { value: 0 }, 'anyone, anything'),
      Object.entries(kinds).map(([k, label]) => h('optgroup', { label }, byKind(k).map((i) => h('option', { value: i.id, selected: i.id === filter.item }, i.name)))))),
    h('div', {}, h('label', {}, 'Show'), h('select', { onchange: (e) => { const v = e.target.value; filter.status = ''; filter.rating = ''; if (v === 'keep') filter.rating = 1; else if (v === 'open') filter.rating = 0; else filter.status = v; load(true); } },
      [['', 'everything'], ['keep', 'keepers'], ['open', 'not rejected'], ['queued', 'waiting'], ['failed', 'failed']].map(([v, l]) =>
        h('option', { value: v, selected: v === (filter.rating === 1 ? 'keep' : filter.rating === 0 ? 'open' : filter.status) }, l))))),
    grid, more);
  await load(true);
  pollTimer = setInterval(() => { if (state.counts.running || state.counts.queued) load(true); }, 8000);
}
async function viewTake(view, id) {
  const t = await api('GET', '/api/takes/' + id);
  const names = (r) => [item(r.character)?.name || 'deleted character', r.outfit && ('wearing ' + (item(r.outfit)?.name || 'a deleted outfit')), r.voice && ('voice ' + (item(r.voice)?.name || 'deleted'))].filter(Boolean).join(', ');
  const rate = (v) => guard(async () => { await api('POST', `/api/takes/${id}/rate`, { rating: t.rating === v ? 0 : v }); go('library', id); });
  const note = h('input', { value: t.note, placeholder: 'note on this take' });
  const left = t.status === 'done' ? h('video', { src: `/media/takes/${t.file}`, poster: `/media/takes/${t.file.replace(/\.mp4$/, '.png')}`, style: `aspect-ratio:${t.settings.width}/${t.settings.height}`, controls: '', loop: '', playsinline: '', autoplay: '' })
    : h('div', { class: 'panel' + (t.status === 'failed' ? ' err' : '') }, t.status === 'failed' ? t.error : t.status === 'running' ? 'Being made…' : 'Waiting in the queue.');
  view.append(h('button', { class: 'btn small', onclick: () => go('library') }, '← Library'),
    h('div', { class: 'detail', style: 'margin-top:12px' }, h('div', {}, left,
      h('div', { class: 'row', style: 'margin-top:10px' },
        h('button', { class: 'btn fit' + (t.rating > 0 ? ' on' : ''), onclick: rate(1) }, '★ Keeper'),
        h('button', { class: 'btn fit' + (t.rating < 0 ? ' on' : ''), onclick: rate(-1) }, '✕ Reject'),
        t.file && h('a', { class: 'btn fit', href: `/media/takes/${t.file}`, download: t.file, style: 'text-decoration:none' }, 'Download')),
      h('div', { class: 'row', style: 'margin-top:10px' }, note, h('button', { class: 'btn fit', onclick: guard(async () => { await api('POST', `/api/takes/${id}/rate`, { rating: t.rating, note: note.value }); toast('Saved'); }) }, 'Save note'))),
    h('div', {},
      h('div', { class: 'dim' }, `#${t.id} · ${t.created.replace('T', ' ').slice(0, 16)} UTC${t.gen_seconds ? ` · made in ${Math.round(t.gen_seconds / 6) / 10} min` : ''} · seed ${t.seed}`),
      t.parent ? h('div', {}, 'Came from ', h('a', { href: '#', style: 'color:var(--accent)', onclick: (e) => { e.preventDefault(); go('library', t.parent); } }, `take #${t.parent}`)) : null,
      h('h2', {}, 'Cast'), t.cast.length ? h('ul', {}, t.cast.map((r) => h('li', {}, names(r)))) : h('div', { class: 'dim' }, 'no references'),
      h('h2', {}, 'Settings'), h('div', {}, (t.label ? t.label + ': ' : '') + settingsText(t.settings)),
      h('h2', {}, 'Prompt'), h('pre', { class: 'prompt' }, t.prompt),
      h('div', { class: 'row', style: 'margin-top:14px' },
        h('button', { class: 'btn main fit', onclick: guard(async () => { await api('POST', `/api/takes/${id}/again`, { count: 4 }); toast('4 more takes queued'); go('library'); }) }, '4 more takes of this'),
        h('button', { class: 'btn fit', onclick: () => { Object.assign(draft, { scene: t.scene, cast: t.cast.map((r) => ({ character: r.character, outfit: r.outfit || 0, voice: r.voice || 0 })) }); saveDraft(); go('create'); } }, 'Change the scene'),
        h('button', { class: 'btn bad fit', onclick: guard(async () => { if (!confirm('Delete this take and its video?')) return; await api('DELETE', '/api/takes/' + id); go('library'); }) }, 'Delete')))));
  if (t.compare) {
    const r = await api('GET', '/api/takes?compare=' + encodeURIComponent(t.compare));
    const pair = r.takes.reverse();
    const verdict = h('input', { placeholder: 'e.g. no visible difference, sparse is faster' });
    view.append(h('div', { class: 'panel', style: 'margin-top:16px' }, h('h2', { style: 'margin-top:0' }, 'Same seed, different settings'),
      h('div', { class: 'pair' }, pair.map((p) => h('div', {}, p.file ? h('video', { src: `/media/takes/${p.file}`, poster: `/media/takes/${p.file.replace(/\.mp4$/, '.png')}`, style: `aspect-ratio:${p.settings.width}/${p.settings.height}`, controls: '', loop: '', muted: '', playsinline: '' }) : h('div', { class: 'dim' }, p.status),
        h('div', { class: 'dim' }, `#${p.id} ${p.label}${p.gen_seconds ? ` · ${Math.round(p.gen_seconds / 6) / 10} min` : ''}`)))),
      h('label', {}, 'What did you see?'), verdict, h('button', { class: 'btn', style: 'margin-top:8px', onclick: guard(async () => {
        if (!verdict.value.trim()) return;
        await api('POST', '/api/notes', { title: 'Compared: ' + pair.map((p) => p.label).join(' vs. '), body: `${verdict.value.trim()}\n\nTakes ${pair.map((p) => '#' + p.id).join(', ')}, seed ${t.seed}.`, tags: 'comparison', enabled: true });
        toast('Added to the playbook'); verdict.value = '';
      }) }, 'Add to the playbook')));
  }
  if (t.status === 'queued' || t.status === 'running') pollTimer = setInterval(async () => { const n = await api('GET', '/api/takes/' + id).catch(() => null); if (n && n.status !== t.status) go('library', id); }, 6000);
}

// ---------- Cast ----------
async function viewCast(view) {
  await refresh();
  for (const [kind, label] of Object.entries(kinds)) {
    const audio = kind === 'voice';
    const name = h('input', { placeholder: 'Name' });
    view.append(h('h2', {}, label), ...byKind(kind).map((it) => {
      const nameIn = h('input', { value: it.name }), desc = h('input', { value: it.description, placeholder: audio ? 'e.g. taken from the street interview' : 'a few words the prompt should carry, e.g. "early thirties, freckles"' });
      const file = h('input', { type: 'file', multiple: '', accept: audio ? 'audio/*' : 'image/*', hidden: true, onchange: guard(async () => {
        const fd = new FormData(); for (const f of file.files) fd.append('file', f);
        await api('POST', `/api/items/${it.id}/assets`, fd); go('cast');
      }) });
      return h('div', { class: 'panel' },
        h('div', { class: 'row' }, h('div', {}, nameIn), h('div', { style: 'flex-grow:3' }, desc),
          h('button', { class: 'btn fit', onclick: guard(async () => { await api('POST', '/api/items', { id: it.id, name: nameIn.value, description: desc.value }); toast('Saved'); }) }, 'Save'),
          h('button', { class: 'btn bad fit', onclick: guard(async () => { if (!confirm(`Delete ${it.name} and its files? Takes made with it stay.`)) return; await api('DELETE', '/api/items/' + it.id); go('cast'); }) }, 'Delete')),
        h('div', { class: 'thumbs' }, it.assets.map((a) => h('div', { class: 'thumb' },
          audio ? h('audio', { src: '/media/refs/' + a.file, controls: '' }) : h('img', { src: '/media/refs/' + a.file, loading: 'lazy' }),
          h('button', { title: 'Remove', onclick: guard(async () => { await api('DELETE', '/api/assets/' + a.id); go('cast'); }) }, '×'))),
          file, h('button', { class: 'btn small', onclick: () => file.click() }, audio ? '+ Audio' : '+ Pictures')));
    }), h('div', { class: 'panel' },
      h('div', { class: 'dim' }, audio ? 'New voice: name it, then add an audio clip of it.' : `New ${kind}: name it, then add its reference pictures.`),
      h('div', { class: 'row', style: 'margin-top:8px' }, name, h('button', { class: 'btn main fit', onclick: guard(async () => { await api('POST', '/api/items', { kind, name: name.value }); go('cast'); }) }, audio ? 'Add, then upload audio' : 'Add, then upload pictures'))));
  }
}

// ---------- Playbook ----------
async function viewPlaybook(view) {
  const notes = await api('GET', '/api/notes');
  const title = h('input', { placeholder: 'What you learned, in a few words' }), body = h('textarea', { style: 'min-height:80px', placeholder: 'The details' });
  view.append(h('div', { class: 'dim' }, 'What worked and what did not. An assistant connected over MCP reads the entries that are switched on before it writes a scene.'),
    h('div', { class: 'panel', style: 'margin-top:10px' }, title, h('div', { style: 'height:8px' }), body,
      h('button', { class: 'btn main', style: 'margin-top:10px', onclick: guard(async () => { await api('POST', '/api/notes', { title: title.value, body: body.value, enabled: true }); go('playbook'); }) }, 'Add')),
    ...notes.map((n) => h('div', { class: 'panel' },
      h('div', { class: 'row' }, h('strong', { style: 'flex-grow:5' }, n.title),
        h('label', { class: 'fit', style: 'margin:0' }, h('input', { type: 'checkbox', checked: n.enabled, onchange: guard(async (e) => { await api('POST', '/api/notes', { ...n, enabled: e.target.checked }); }) }), ' in use'),
        h('button', { class: 'btn bad small fit', onclick: guard(async () => { if (!confirm('Delete this entry?')) return; await api('DELETE', '/api/notes/' + n.id); go('playbook'); }) }, 'Delete')),
      h('pre', { class: 'prompt' }, n.body), h('div', { class: 'dim' }, n.created.slice(0, 10) + (n.tags ? ' · ' + n.tags : '')))));
}

// ---------- Settings ----------
async function viewSettings(view) {
  await refresh();
  const models = await api('GET', '/api/models').catch((e) => { toast(e.message, true); return { checkpoints: [], loras: [] }; });
  const form = (p) => {
    const s = { ...p.settings };
    const field = (label, key, type, extra) => h('div', {}, h('label', {}, label), h('input', { type, value: s[key], ...extra, oninput: (e) => (s[key] = type === 'number' ? +e.target.value : e.target.value) }));
    const pick = (label, key, list, none) => h('div', {}, h('label', {}, label), h('select', { onchange: (e) => (s[key] = e.target.value) }, none && h('option', { value: '' }, none),
      [...new Set([s[key], ...list].filter(Boolean))].map((m) => h('option', { value: m, selected: m === s[key] }, m))));
    const name = h('input', { value: p.name, placeholder: 'Name of the new preset' });
    return h('details', { class: 'panel', open: !p.id }, h('summary', {}, p.id ? `${p.name}: ${settingsText(s)}` : 'New preset'), h('label', {}, 'Name'), name,
      pick('Checkpoint', 'checkpoint', models.checkpoints), pick('LoRA', 'lora', models.loras, 'none'),
      h('div', { class: 'row' }, field('Steps', 'steps', 'number'), field('Width', 'width', 'number', { step: 16 }), field('Height', 'height', 'number', { step: 16 }), field('Seconds', 'seconds', 'number', { step: 0.5 })),
      h('div', { class: 'row' }, field('Sampler', 'sampler', 'text'), field('Scheduler', 'scheduler', 'text'),
        h('div', {}, h('label', {}, 'Reference size'), h('select', { onchange: (e) => (s.ref_size = e.target.value) }, ['match', 'max'].map((v) => h('option', { value: v, selected: v === s.ref_size }, v === 'match' ? 'match the video (fast)' : 'full (slower, closer likeness)'))))),
      h('div', { class: 'row' }, h('label', { style: 'margin:0' }, h('input', { type: 'checkbox', checked: s.sparse, onchange: (e) => (s.sparse = e.target.checked) }), ' Sparse attention (faster on long clips)'), field('Sparseness (tau)', 'tau', 'number', { step: 0.05 })),
      h('div', { class: 'row', style: 'margin-top:12px' },
        h('button', { class: 'btn main fit', onclick: guard(async () => { await api('POST', '/api/presets', { id: p.id, name: name.value, settings: s }); toast('Saved'); go('settings'); }) }, p.id ? 'Save' : 'Add preset'),
        p.id ? h('button', { class: 'btn bad fit', onclick: guard(async () => { if (!confirm('Delete this preset?')) return; await api('DELETE', '/api/presets/' + p.id); go('settings'); }) }, 'Delete') : null));
  };
  const template = state.presets[0]?.settings || { checkpoint: models.checkpoints[0] || '', lora: '', steps: 8, sampler: 'res_multistep', scheduler: 'simple', width: 768, height: 1024, seconds: 5, sparse: true, tau: 1.3, ref_size: 'match' };
  view.append(h('h2', {}, 'Settings presets'), h('div', { class: 'dim', style: 'margin-bottom:10px' }, 'Tap a preset to change it.'), ...state.presets.map(form), form({ id: 0, name: '', settings: template }));
}

go('create');
