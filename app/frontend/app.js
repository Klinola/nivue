import { Call, Events } from '/wails/runtime.js';

const call = (method, ...args) => Call.ByName('main.Service.' + method, ...args);

let ST = null;          // latest Status from Go
let SET = null;         // settings being edited
let setMsg = '';        // result of the last save
let preview = [];       // example paths for the pattern being edited
let previewErr = '';
let CARD = null;        // card browser contents
let FILTER = 'new';
const SEL = new Set();  // selected shot ids
let importMsg = '';
let SET_AUTO = true;    // background sync copies everything new

const PAGES = [
  ['overview', 'Overview'], ['import', 'Import'], ['tasks', 'Tasks'],
  ['library', 'Library', 'later'], ['camera', 'Camera'], ['settings', 'Settings'],
];

const PRESETS = [
  ['By date', '{yyyy}/{yyyy}-{mm}-{dd}/{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}'],
  ['By month', '{yyyy}/{yyyy}-{mm}/{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}'],
  ['Flat', '{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}'],
];

const KIND_NOTES = {
  NEF: 'Raw files', JPG: 'Includes in-camera resizes and edits', HIF: 'HLG HEIF',
  MOV: 'Video; large and slow over Wi-Fi', MP4: 'Video',
};

const I = {
  overview: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><rect x="3" y="3" width="7" height="9" rx="1.5"/><rect x="14" y="3" width="7" height="5" rx="1.5"/><rect x="14" y="12" width="7" height="9" rx="1.5"/><rect x="3" y="16" width="7" height="5" rx="1.5"/></svg>',
  import: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="M12 3v12"/><path d="M7 10l5 5 5-5"/><path d="M4 19h16"/></svg>',
  tasks: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="M4 6h16"/><path d="M4 12h10"/><path d="M4 18h7"/></svg>',
  library: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><rect x="3" y="5" width="18" height="14" rx="2"/><circle cx="9" cy="10" r="1.6"/><path d="M21 16l-5-5-8 8"/></svg>',
  camera: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="M4 8h3l2-3h6l2 3h3v11H4z"/><circle cx="12" cy="13" r="3.5"/></svg>',
  settings: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><circle cx="12" cy="12" r="3"/><path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M4.9 19.1L7 17M17 7l2.1-2.1"/></svg>',
  warn: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="#E2592A" stroke-width="2" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 7v6M12 16.5v.5"/></svg>',
  ok: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="#9CCB8F" stroke-width="2" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M8 12.5l3 3 5-6"/></svg>',
};

// ---------- formatting ----------

const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const gb = (n) => (n / 1e9).toFixed(1) + ' GB';
const mb = (n) => (n / 1e6).toFixed(1) + ' MB';
const size = (n) => (n >= 1e9 ? gb(n) : mb(n));
const pct = (a, b) => (b > 0 ? Math.min(100, Math.round((a / b) * 100)) : 0);

function ago(iso) {
  if (!iso) return 'never';
  const s = (Date.now() - new Date(iso)) / 1000;
  if (s < 60) return 'just now';
  if (s < 3600) return Math.round(s / 60) + ' min ago';
  if (s < 86400) return Math.round(s / 3600) + ' h ago';
  return new Date(iso).toLocaleDateString();
}

function when(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  const today = new Date().toDateString() === d.toDateString();
  const t = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  return today ? 'Today ' + t : d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' + t;
}

function dayLabel(date) {
  const d = new Date(date + 'T12:00:00');
  return d.toLocaleDateString([], { weekday: 'short', month: 'short', day: 'numeric' });
}

function eta(s) {
  if (!s.rate || s.bytesTotal <= s.bytesDone) return '--';
  const sec = (s.bytesTotal - s.bytesDone) / s.rate;
  return sec < 90 ? Math.max(1, Math.round(sec)) + ' s' : Math.round(sec / 60) + ' min';
}

const STATE = {
  setup: 'Needs setup', waiting: 'Waiting for camera', checking: 'Checking', syncing: 'Syncing',
  idle: 'Up to date', paused: 'Paused', error: 'Needs attention',
};

// ---------- instruments ----------

function lcd() {
  const c = ST.camera, s = ST.sync;
  const slots = c.slots || [];
  const free = (i) => (slots[i] ? (slots[i].empty ? '----' : (slots[i].free / 1e9).toFixed(1) + 'G') : '----');
  const bars = c.battery < 0 || !c.online ? '' : [25, 50, 75, 100].map((t) => `<i class="${c.battery >= t - 12 ? '' : 'off'}"></i>`).join('');
  const count = s.toCopy ? `${String(s.done).padStart(3, '0')}/${String(s.toCopy).padStart(3, '0')}` : (s.found ? 'DONE' : '---');
  const rate = s.state === 'paused' ? 'PAUSE' : s.state === 'syncing' && s.rate ? (s.rate / 1e6).toFixed(1) + 'MB/s' : '--';
  return `<div class="lcd" role="status" aria-label="Camera status">
    <span><span class="lbl">BODY</span><span class="seg">${c.online ? esc(c.model) : 'OFF'}</span></span>
    <span><span class="lbl">BATT</span>${bars ? `<span class="batt" aria-label="Battery ${c.battery} percent">${bars}</span>` : '<span class="seg">--</span>'}</span>
    <span><span class="lbl">SD1</span><span class="seg">${c.online ? free(0) : '----'}</span></span>
    <span><span class="lbl">SD2</span><span class="seg">${c.online ? free(1) : '----'}</span></span>
    <span style="margin-left:auto"><span class="lbl">SYNC</span><span class="seg ${s.state === 'paused' ? 'blink' : ''}">${count}</span></span>
    <span><span class="lbl">RATE</span><span class="seg">${rate}</span></span>
    <span><span class="lbl">BKUP</span><span class="seg">${({ off: 'OFF', waiting: '--', copying: 'COPY', ok: 'OK', unavailable: 'N/A', problem: 'ERR' })[ST.backup.state] || '--'}</span></span>
  </div>`;
}

// A knurled dial that turns so the current value sits under a fixed index.
function dial(p, label) {
  const R = 78, cx = 95, cy = 100, span = 300, rot = (-p / 100) * span;
  let ticks = '', knurl = '';
  for (let i = 0; i <= 100; i += 5) {
    const a = ((i / 100) * span - 90) * Math.PI / 180, r1 = i % 20 === 0 ? R - 16 : R - 10;
    ticks += `<line x1="${cx + Math.cos(a) * (R - 4)}" y1="${cy + Math.sin(a) * (R - 4)}" x2="${cx + Math.cos(a) * r1}" y2="${cy + Math.sin(a) * r1}" stroke="#ECEBE4" stroke-width="${i % 20 === 0 ? 1.6 : 1}"/>`;
    if (i % 20 === 0) ticks += `<text x="${cx + Math.cos(a) * (R - 28)}" y="${cy + Math.sin(a) * (R - 28) + 4}" fill="${i === 100 ? '#E2592A' : '#ECEBE4'}" font-size="11" font-family="IBM Plex Mono" text-anchor="middle">${i}</text>`;
  }
  for (let i = 0; i < 72; i++) {
    const a = i * 5 * Math.PI / 180;
    knurl += `<line x1="${cx + Math.cos(a) * R}" y1="${cy + Math.sin(a) * R}" x2="${cx + Math.cos(a) * (R + 7)}" y2="${cy + Math.sin(a) * (R + 7)}" stroke="#3A3A37" stroke-width="2.2"/>`;
  }
  return `<svg width="190" height="196" viewBox="0 0 190 196" role="img" aria-label="${esc(label)}">
    <polygon points="${cx - 7},6 ${cx + 7},6 ${cx},16" fill="#E2592A"/>
    <circle cx="${cx}" cy="${cy}" r="${R + 8}" fill="#1A1A19"/>
    <g transform="rotate(${rot} ${cx} ${cy})" style="transition:transform .6s">${knurl}<circle cx="${cx}" cy="${cy}" r="${R}" fill="#121211" stroke="#2E2E2B"/>${ticks}</g>
    <circle cx="${cx}" cy="${cy}" r="30" fill="#0B0B0A" stroke="#2E2E2B"/>
    <text x="${cx}" y="${cy + 2}" fill="#ECEBE4" font-size="20" font-family="IBM Plex Mono" text-anchor="middle">${p}</text>
    <text x="${cx}" y="${cy + 16}" fill="#A3A29A" font-size="8" letter-spacing="2" font-family="Jost" text-anchor="middle">PERCENT</text>
  </svg>`;
}

// A light-meter style needle gauge.
function meter(p, label) {
  const cx = 110, cy = 104, R = 84, a0 = -150, a1 = -30, a = (a0 + (a1 - a0) * Math.max(0, p) / 100) * Math.PI / 180;
  let marks = '';
  for (let i = 0; i <= 10; i++) {
    const t = (a0 + (a1 - a0) * i / 10) * Math.PI / 180, r2 = i % 5 === 0 ? R - 12 : R - 7;
    marks += `<line x1="${cx + Math.cos(t) * R}" y1="${cy + Math.sin(t) * R}" x2="${cx + Math.cos(t) * r2}" y2="${cy + Math.sin(t) * r2}" stroke="${i < 2 ? '#E2592A' : '#1C1C1A'}" stroke-width="${i % 5 === 0 ? 1.8 : 1.1}"/>`;
  }
  const lbl = (deg, ch, col) => `<text x="${cx + Math.cos(deg * Math.PI / 180) * (R - 26)}" y="${cy + Math.sin(deg * Math.PI / 180) * (R - 26) + 4}" font-size="11" font-family="Jost" fill="${col}" text-anchor="middle">${ch}</text>`;
  return `<svg width="220" height="120" viewBox="0 0 220 120" role="img" aria-label="${esc(label)}">
    <rect x="1" y="1" width="218" height="118" rx="3" fill="#E9E6DA" stroke="#6E6F6B"/>
    ${marks}${lbl(a0, 'E', '#E2592A')}${lbl(a1, 'F', '#1C1C1A')}
    <text x="${cx}" y="${cy - 30}" font-size="9" letter-spacing="3" font-family="Jost" fill="#3A3A37" text-anchor="middle">BATTERY</text>
    ${p >= 0 ? `<line x1="${cx}" y1="${cy}" x2="${cx + Math.cos(a) * (R - 4)}" y2="${cy + Math.sin(a) * (R - 4)}" stroke="#141413" stroke-width="1.6" style="transition:all .6s"/>` : ''}
    <circle cx="${cx}" cy="${cy}" r="6" fill="#2A2A28"/>
  </svg>`;
}

const plate = (title) => `<div class="plate"><span class="screw"></span><h1>${title}</h1><span class="screw"></span></div>`;
const bar = (p, cls = '') => `<div class="bar ${cls}"><div style="width:${p}%"></div></div>`;

// ---------- pages ----------

const v = {};

v.overview = () => {
  const c = ST.camera, s = ST.sync, card = ST.card, lib = ST.library;
  const busy = s.state === 'syncing' || s.state === 'checking';
  const p = s.toCopy ? pct(s.bytesDone, s.bytesTotal) : (s.state === 'idle' ? 100 : 0);
  const slot = (sl) => sl.empty
    ? `<div class="kv"><span>${esc(sl.label)}</span><span class="faint">Empty</span></div>`
    : `<div><div class="kv"><span>${esc(sl.label)}</span><span>${gb(sl.capacity - sl.free)} / ${gb(sl.capacity)}</span></div><div style="margin-top:10px">${bar(pct(sl.capacity - sl.free, sl.capacity))}</div></div>`;
  const handledAll = card.onCard > 0 && card.handled >= card.onCard;
  return `
<div class="head"><div>${plate('Overview')}<p class="sub">New pictures copy on their own whenever the camera joins your network.</p></div>
<div class="row" style="gap:10px">
  <button class="btn" data-act="syncnow" ${busy ? 'disabled' : ''}>Check now</button>
  <button class="btn primary" data-act="${s.state === 'paused' ? 'resume' : 'pause'}">${s.state === 'paused' ? 'Resume' : 'Pause'}</button>
</div></div>
${s.state === 'setup' ? `<div class="notice">Choose where your photos should go. <a href="#settings">Open Settings →</a></div>` : ''}
${s.state === 'error' ? `<div class="notice">${esc(s.message)}</div>` : ''}
<section class="cards">
  <article class="card">
    <div class="kv" style="align-items:flex-start"><div><div class="label">Camera</div><div class="big">${c.model ? esc(c.model) : 'No camera yet'}</div></div>
      <span class="pill ${c.online ? 'ok' : ''}">${c.online ? 'Online' : 'Offline'}</span></div>
    ${c.online ? `
      <div><div class="kv"><span>Battery</span><span>${c.battery >= 0 ? c.battery + '%' : '--'}</span></div><div style="margin-top:10px">${bar(Math.max(0, c.battery))}</div></div>
      ${(c.slots || []).map(slot).join('')}`
    : `<p class="muted" style="margin:0;font-size:13px">Last seen ${esc(ago(c.lastSeen))}. Turn on the camera with its Connect to computer profile selected.</p>`}
    <a href="#camera" style="font-size:13px">Camera details →</a>
  </article>
  <article class="card">
    <div class="kv" style="align-items:flex-start"><div><div class="label">Sync</div><div class="big">${STATE[s.state] || s.state}</div></div>
      ${s.toCopy ? `<span class="counter"><b>${s.done}</b><span>of ${s.toCopy}</span></span>` : ''}</div>
    <div class="dialwrap">${dial(p, 'Sync ' + p + ' percent')}
      <div style="display:flex;flex-direction:column;gap:6px;font-size:13px;min-width:150px">
        <div class="kv"><span>Copied</span><span>${s.toCopy ? size(s.bytesDone) + ' / ' + size(s.bytesTotal) : '--'}</span></div>
        <div class="kv"><span>Left</span><span>${s.state === 'syncing' ? eta(s) : '--'}</span></div>
        <div class="kv"><span>Rate</span><span>${s.state === 'syncing' && s.rate ? (s.rate / 1e6).toFixed(1) + ' MB/s' : '--'}</span></div>
        <div class="kv"><span>Next check</span><span>${s.state === 'paused' ? 'paused' : busy ? 'now' : s.nextCheck ? new Date(s.nextCheck).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '--'}</span></div>
      </div></div>
    ${s.current ? `<div class="well"><div class="faint">Copying</div><div class="mono">${esc(s.current.name)}</div><div style="margin-top:8px">${bar(pct(s.current.done, s.current.size), 'acc')}</div></div>` : ''}
    ${s.message && s.state !== 'error' ? `<div class="faint">${esc(s.message)}</div>` : ''}
    <a href="#tasks" style="font-size:13px">View tasks →</a>
  </article>
  <article class="card">
    <div><div class="label">Card safety</div><div class="big">${card.onCard === 0 ? 'Nothing read yet' : card.safe ? 'Safe to format' : 'Not safe to format'}</div></div>
    ${card.onCard ? `<ul class="checks">
      <li>${handledAll ? I.ok : I.warn}<span>In the library: <b>${card.handled} of ${card.onCard}</b>${card.handled < card.onCard ? `, ${card.onCard - card.handled} not copied yet` : ''}</span></li>
      ${card.excluded ? `<li>${I.warn}<span><b>${card.excluded}</b> files are of a kind you chose not to copy</span></li>` : ''}
      ${ST.backup.state === 'off'
        ? `<li>${I.warn}<span>Second copy: <b>not set up</b>. Without one nivue never says a card is safe to format.</span></li>`
        : `<li>${card.backed >= card.handled && card.handled > 0 ? I.ok : I.warn}<span>Backed up: <b>${card.backed} of ${card.handled}</b>${ST.backup.state === 'unavailable' ? ' · backup drive not connected' : ST.backup.state === 'copying' ? ' · copying now' : ''}</span></li>`}
      ${card.safe ? `<li>${I.ok}<span>Every file is in two verified places. Format the card in the camera when you are ready.</span></li>` : ''}
    </ul>` : '<p class="muted" style="margin:0;font-size:13px">The check runs the next time the camera is connected.</p>'}
    ${ST.backup.state === 'off' ? '<a href="#settings" style="font-size:13px">Set up a backup →</a>' : ''}
  </article>
</section>
<section class="row">
  <article class="card" style="flex:2 1 480px;min-width:0;gap:0">
    <div class="kv" style="margin-bottom:8px"><h2>Recent days</h2><button class="btn" data-act="openlib" style="padding:5px 10px">Open folder</button></div>
    ${(lib.days || []).length ? lib.days.map((d) => `
      <div style="display:flex;align-items:center;gap:16px;padding:12px 0;border-top:1px solid var(--line);flex-wrap:wrap">
        <div class="frames">${(d.samples || []).map((x) => `<div class="fr"><img src="/thumb?p=${encodeURIComponent(x.path)}" alt="Photo taken at ${esc(x.time)}" loading="lazy"><span>${esc(x.time.replace(':', ' '))}</span></div>`).join('')}</div>
        <div style="flex:1 1 160px"><div style="font-weight:500">${dayLabel(d.date)}</div><div class="muted" style="font-size:13px">${d.files} files · ${size(d.bytes)}</div></div>
      </div>`).join('') : '<div class="empty">Nothing in the library yet.</div>'}
  </article>
  <article class="card" style="flex:1 1 260px;min-width:0">
    <h2>Library</h2><div class="muted mono">${esc(lib.path || 'Not chosen')}</div>
    <div class="row" style="gap:24px"><div class="stat"><div class="n">${lib.files}</div><div class="faint">files</div></div><div class="stat"><div class="n">${gb(lib.bytes || 0)}</div><div class="faint">on disk</div></div></div>
    ${Object.entries(lib.byKind || {}).sort().map(([k, n]) => `<div class="kv"><span>${esc(k)}</span><span>${n}</span></div>`).join('')}
  </article>
</section>`;
};

v.tasks = () => {
  const s = ST.sync;
  const rows = [];
  if (s.current) rows.push({ ...s.current, status: pct(s.current.done, s.current.size) + '%', p: pct(s.current.done, s.current.size) });
  for (const f of (s.queue || []).slice(0, 14)) rows.push({ ...f, status: rows.length === (s.current ? 1 : 0) ? 'next' : 'waiting', p: 0 });
  const more = Math.max(0, (s.queue || []).length - 14);
  return `
<div class="head"><div>${plate('Tasks')}<p class="sub">What nivue is copying, what is next, and what went wrong.</p></div>
<div class="row" style="gap:10px"><button class="btn" data-act="syncnow">Check now</button>
<button class="btn primary" data-act="${s.state === 'paused' ? 'resume' : 'pause'}">${s.state === 'paused' ? 'Resume' : 'Pause'}</button></div></div>
<section class="card">
  <div class="kv" style="font-size:14px"><b>${STATE[s.state] || s.state}${s.toCopy ? ` · ${s.done} of ${s.toCopy}` : ''}</b><span class="faint">${s.state === 'syncing' && s.rate ? (s.rate / 1e6).toFixed(1) + ' MB/s · ' + eta(s) + ' left' : esc(s.message || '')}</span></div>
  ${bar(s.toCopy ? pct(s.bytesDone, s.bytesTotal) : 0, 'acc thick')}
  <div class="row muted" style="gap:24px;font-size:13px"><span><b style="color:var(--text)">${s.done}</b> copied</span><span><b style="color:var(--text)">${Math.max(0, s.toCopy - s.done - s.failed)}</b> waiting</span><span><b style="color:var(--text)">${s.failed}</b> failed</span><span><b style="color:var(--text)">${s.toCopy ? size(s.bytesDone) + ' of ' + size(s.bytesTotal) : '--'}</b></span></div>
</section>
<section class="row">
  <div class="card" style="flex:3 1 460px;min-width:0;padding:12px 20px">
    <h2 style="margin-top:6px">Queue</h2>
    ${rows.length ? `<div style="overflow-x:auto"><table><thead><tr><th>File</th><th>Size</th><th style="width:36%">Progress</th></tr></thead><tbody>
      ${rows.map((r) => `<tr><td class="mono">${esc(r.name)}</td><td class="muted">${size(r.size)}</td><td><div style="display:flex;gap:8px;align-items:center"><div style="flex:1">${bar(r.p, 'acc')}</div><span class="faint" style="min-width:56px;text-align:right">${r.status}</span></div></td></tr>`).join('')}
    </tbody></table></div>${more ? `<div class="faint">and ${more} more</div>` : ''}` : '<div class="empty">Nothing waiting to be copied.</div>'}
  </div>
  <div style="flex:2 1 300px;min-width:0;display:flex;flex-direction:column;gap:16px">
    ${(s.problems || []).length ? `<div class="card" style="background:var(--warn-bg);border-color:var(--warn-line)">
      <h2>Needs attention</h2>
      ${s.problems.map((f) => `<div><div class="mono" style="font-weight:500">${esc(f.name)}</div><div style="color:var(--warn-fg);font-size:13px">${esc(f.error)}</div></div>`).join('')}
      <p style="margin:0;color:var(--warn-fg);font-size:13px">Copied parts are kept; the next check continues where it stopped.</p>
      <div><button class="btn primary" data-act="syncnow">Retry now</button></div>
    </div>` : ''}
    ${backupCard()}
    <div class="card" style="gap:0"><h2 style="margin-bottom:8px">History</h2>
      ${(ST.runs || []).length ? ST.runs.map((r) => `<div class="kv" style="padding:8px 0;border-top:1px solid var(--line)"><span style="color:var(--text)">${when(r.started)}</span><span class="muted" style="font-family:inherit;font-size:13px">${!r.finished ? 'Interrupted' : r.copied ? r.copied + ' copied' + (r.failed ? ', ' + r.failed + ' failed' : '') : r.found ? 'Nothing new' : esc(r.note || 'No camera')}</span></div>`).join('') : '<div class="empty">No runs yet.</div>'}
    </div>
  </div>
</section>`;
};

function backupCard() {
  const b = ST.backup;
  if (b.state === 'off') return `<div class="card"><h2>Second copy</h2><p class="muted" style="margin:0;font-size:13px">No backup location yet.</p><a href="#settings" style="font-size:13px">Set one up →</a></div>`;
  const label = { waiting: 'Waiting', copying: 'Copying', ok: 'Up to date', unavailable: 'Not reachable', problem: 'Needs attention' }[b.state] || b.state;
  return `<div class="card" ${b.state === 'problem' || b.state === 'unavailable' ? 'style="background:var(--warn-bg);border-color:var(--warn-line)"' : ''}>
    <div class="kv" style="font-size:14px"><h2>Second copy</h2><span class="pill ${b.state === 'ok' ? 'ok' : b.state === 'copying' ? 'busy' : ''}">${label}</span></div>
    <div class="muted mono">${esc(b.target)}</div>
    <div class="kv"><span>Backed up</span><span>${b.backed} / ${b.total}</span></div>
    ${b.state === 'copying' ? `${bar(pct(b.bytesDone, b.bytes), 'acc')}<div class="faint">${b.done + 1} of ${b.toCopy} · <span class="mono">${esc(b.current)}</span></div>` : ''}
    ${b.message ? `<div style="font-size:13px;color:var(--warn-fg)">${esc(b.message)}</div>` : ''}
    ${(b.failed || []).slice(0, 5).map((f) => `<div><div class="mono">${esc(f.name)}</div><div class="err">${esc(f.error)}</div></div>`).join('')}
    ${b.last ? `<div class="faint">Last checked ${esc(when(b.last))}</div>` : ''}
  </div>`;
}

v.camera = () => {
  const c = ST.camera;
  const clock = c.clock ? new Date(c.clock) : null;
  const drift = clock ? Math.round((clock - Date.now()) / 1000) : null;
  return `
<div class="head"><div>${plate('Camera')}<p class="sub">What the connected body reports. Settings changes come in a later version.</p></div><span class="pill ${c.online ? 'ok' : ''}">${c.online ? 'Online' : 'Offline'}</span></div>
${c.model ? '' : '<div class="notice">No camera has connected yet.</div>'}
<section class="gauge">
  <div class="card" style="align-items:flex-start"><div class="label">Battery</div>${meter(c.online ? c.battery : -1, 'Battery ' + c.battery + ' percent')}<div class="faint">${c.online && c.battery >= 0 ? c.battery + '%' : 'Unknown while offline'}</div></div>
  ${(c.slots || []).map((sl) => `<div class="card"><div class="label">${esc(sl.label)}</div><div class="big">${sl.empty ? 'Empty' : gb(sl.free) + ' free'}</div><div class="faint">${sl.empty ? 'No card' : 'of ' + gb(sl.capacity)}</div></div>`).join('')}
  <div class="card"><div class="label">Body</div><div class="big">${esc(c.model || '--')}</div><div class="faint">Serial ${esc(c.serial || '--')}</div></div>
</section>
<section class="row">
  <div class="card" style="flex:1 1 360px">
    <h2>Clock</h2>
    <div class="kv"><span>Camera</span><span>${clock ? clock.toLocaleString() : '--'}</span></div>
    <div class="kv"><span>Read</span><span>${esc(ago(c.lastSeen))}</span></div>
    ${drift !== null && Math.abs(drift) > 30 ? `<div class="muted" style="font-size:13px">The camera clock differs from this computer by about ${Math.abs(drift)} s. Capture times in new files carry that offset.</div>` : ''}
    <div><button class="btn" disabled title="Comes in a later version">Set camera clock</button></div>
  </div>
</section>`;
};

v.later = (title, what) => `
<div class="head"><div>${plate(title)}<p class="sub">${what}</p></div></div>
<div class="notice">This screen comes in a later version. Background sync already copies everything new.</div>`;
const STATE_TAG = { new: 'New', library: 'In library', deleted: 'Deleted here', excluded: 'Not copied', picked: 'Queued' };
const FILTERS = [
  ['new', 'New', (sh) => sh.state === 'new' || sh.state === 'picked'],
  ['all', 'All', () => true],
  ['library', 'In library', (sh) => sh.state === 'library'],
  ['raw', 'RAW', (sh) => sh.kinds.includes('NEF')],
  ['jpg', 'JPG', (sh) => sh.kinds.includes('JPG')],
  ['video', 'Video', (sh) => /MOV|MP4/.test(sh.kinds)],
];
const kindLabel = (k) => k.replace('NEF', 'RAW');
const selectable = (sh) => sh.state !== 'library' && sh.state !== 'picked';

function allShots() { return (CARD?.shoots || []).flatMap((s) => s.shots); }

function shootTitle(s) {
  const a = new Date(s.start), b = new Date(s.end);
  const t = (d) => d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  return `${a.toLocaleDateString([], { weekday: 'short', month: 'short', day: 'numeric' })} · ${t(a)}${+a === +b ? '' : '–' + t(b)}`;
}

v.import = () => {
  const head = `<div class="head"><div>${plate('Import')}<p class="sub">What is on the card right now. Pick shots to import${ST && SET_AUTO ? ', or let background sync take everything new' : ''}.</p></div>
    <div class="faint" style="font-size:13px">${CARD?.ready ? 'Card read ' + esc(ago(CARD.read)) : ''}</div></div>`;
  if (!CARD) return head + '<div class="empty">Loading…</div>';
  if (!CARD.ready) return head + '<div class="notice">The card is read the next time the camera connects. Turn it on with its Connect to computer profile selected.</div>';
  const f = FILTERS.find((x) => x[0] === FILTER) || FILTERS[0];
  const counts = Object.fromEntries(FILTERS.map(([id, , fn]) => [id, allShots().filter(fn).length]));
  const shoots = CARD.shoots.map((s) => ({ ...s, shots: s.shots.filter(f[2]) })).filter((s) => s.shots.length);
  const sel = allShots().filter((sh) => SEL.has(sh.id));
  const selBytes = sel.reduce((n, sh) => n + sh.size, 0);
  return head + `
<div class="row" style="gap:8px;align-items:center">
  ${FILTERS.map(([id, label]) => `<button class="chip ${FILTER === id ? 'on' : ''}" data-act="filter" data-id="${id}">${label} ${counts[id]}</button>`).join('')}
</div>
${shoots.length ? shoots.map((s) => `
<section style="display:flex;flex-direction:column;gap:10px">
  <div class="row" style="align-items:baseline;gap:12px"><h2>${shootTitle(s)}</h2><span class="muted" style="font-size:13px">${s.shots.length} shots${s.new ? ` · ${s.new} new` : ''}</span>
    ${s.shots.some(selectable) ? `<button data-act="selshoot" data-id="${esc(s.id)}" style="margin-left:auto;background:none;border:none;color:var(--accent);cursor:pointer;font-size:13px">Select all new</button>` : ''}</div>
  <div class="film"><span class="edge">NIVUE 400 ▸ ${esc(s.id.slice(4, 8))}</span><div class="thumbs">
  ${s.shots.map((sh) => {
    const on = SEL.has(sh.id), t = new Date(sh.time);
    const time = t.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    const isMovie = /MOV|MP4/.test(sh.kinds);
    return `<button class="tile ${on ? 'sel' : ''}" data-act="pick" data-id="${esc(sh.id)}" aria-pressed="${on}" ${selectable(sh) ? '' : 'aria-disabled="true"'} aria-label="${esc(kindLabel(sh.kinds))} ${sh.shutter ? 'shot ' + sh.shutter : ''} at ${time}, ${STATE_TAG[sh.state]}">
      <div class="img" style="background:#1A1A19;opacity:${sh.state === 'library' && !on ? 0.55 : 1}">
        ${isMovie ? '<span class="movie">MOVIE</span>' : `<img src="/cardthumb?k=${encodeURIComponent(sh.thumb)}" alt="" loading="lazy">`}
        <span class="imprint">${time.replace(':', ' ')}</span></div>
      <span class="tag l">${esc(kindLabel(sh.kinds))}${sh.derived ? ' · edit' : ''}</span>
      <span class="tag r ${sh.state === 'new' ? 'new' : ''}">${STATE_TAG[sh.state]}</span>
      <div class="cap"><span class="fr">${sh.shutter ? '▸ ' + sh.shutter : '▸ —'}</span><span>${size(sh.size)}</span></div>
    </button>`;
  }).join('')}
  </div></div>
</section>`).join('') : '<div class="card muted">Nothing on the card matches this filter.</div>'}
<div class="dock">
  <div style="flex:1 1 260px;min-width:0"><div style="font-weight:500">${sel.length ? `${sel.length} selected · ${size(selBytes)}` : 'Nothing selected'}</div>
    <div class="muted mono">to ${esc(ST.library.path || 'the library')}</div></div>
  ${importMsg}
  <button class="btn" data-act="clearsel" ${sel.length ? '' : 'disabled'}>Clear</button>
  <button class="btn primary" data-act="import" ${sel.length ? '' : 'disabled'}>Import selected</button>
</div>`;
};
v.library = () => v.later('Library', 'Browse, cull and rate what is in the library.');

v.settings = () => {
  if (!SET) return `<div class="head"><div>${plate('Settings')}</div></div><div class="empty">Loading…</div>`;
  const preset = PRESETS.findIndex(([, p]) => p === SET.pattern);
  return `
<div class="head"><div>${plate('Settings')}<p class="sub">Shared with the nivue command line.</p></div>
<div class="row" style="gap:10px;align-items:center">${setMsg}<button class="btn primary" data-act="save">Save</button></div></div>
<section class="card"><h2>Library folder</h2>
  <div class="row" style="gap:10px;align-items:center"><input class="field mono" id="f-lib" style="flex:1 1 320px" value="${esc(SET.library)}" aria-label="Library folder" placeholder="Choose a folder"><button class="btn" data-act="choose">Choose…</button></div>
  <p class="muted" style="margin:0;font-size:13px">Files already in the folder are recognised and not copied again. nivue keeps its state in a .nivue folder inside, so the library can be moved or renamed.</p>
</section>
<section class="card"><h2>Second copy</h2>
  <div class="row" style="gap:10px;align-items:center"><input class="field mono" id="f-backup" style="flex:1 1 320px" value="${esc(SET.backup)}" aria-label="Backup location" placeholder="Off"><button class="btn" data-act="choosebackup">Choose…</button><button class="btn" data-act="clearbackup" ${SET.backup ? '' : 'disabled'}>Turn off</button></div>
  <p class="muted" style="margin:0;font-size:13px">An external drive or a network share. Every file is copied with the same folders and names, then read back and checked. Only when both copies match does nivue call a card safe to format.</p>
</section>
<section class="card"><h2>Folders and file names</h2>
  <div class="row" style="gap:8px" role="radiogroup" aria-label="Preset">${PRESETS.map(([l], i) => `<button class="chip ${i === preset ? 'on' : ''}" role="radio" aria-checked="${i === preset}" data-act="preset" data-id="${i}">${l}</button>`).join('')}</div>
  <label class="muted" style="font-size:13px;display:flex;flex-direction:column;gap:6px">Pattern (folders separated by /, extension added automatically)
    <input class="field mono" id="f-pattern" value="${esc(SET.pattern)}"></label>
  <div class="row" style="gap:6px;font-size:12px;align-items:center"><span class="faint">Fields:</span>${['{yyyy}', '{mm}', '{dd}', '{HH}', '{MM}', '{SS}', '{shutter}', '{serial}', '{kind}'].map((t) => `<code style="padding:3px 8px;border-radius:2px;background:#232321">${t}</code>`).join('')}</div>
  <div class="well"><div class="faint" style="margin-bottom:6px">Preview</div>${previewErr ? `<div class="err">${esc(previewErr)}</div>` : preview.map((l) => `<div class="mono" style="padding:2px 0">${esc(l)}</div>`).join('')}</div>
</section>
<section class="card"><h2>Copying</h2>
  <label style="display:flex;gap:10px"><input type="radio" name="auto" value="1" ${SET.autoCopy ? 'checked' : ''} style="margin-top:3px"><span>Copy every new file automatically<br><span class="muted" style="font-size:13px">Whenever the camera is on the network.</span></span></label>
  <label style="display:flex;gap:10px"><input type="radio" name="auto" value="0" ${SET.autoCopy ? '' : 'checked'} style="margin-top:3px"><span>Only copy what I pick on the Import screen<br><span class="muted" style="font-size:13px">The card is still read in the background, so it is ready to browse.</span></span></label>
</section>
<section class="card" style="gap:0"><h2 style="margin-bottom:8px">What to copy automatically</h2>
  ${Object.keys(SET.kinds).map((k) => `<label class="row" style="align-items:center;gap:12px;padding:8px 0;border-top:1px solid var(--line)"><input type="checkbox" data-kind="${k}" ${SET.kinds[k] ? 'checked' : ''}><b style="width:60px;font-weight:500">${k}</b><span class="muted" style="font-size:13px">${KIND_NOTES[k] || ''}</span></label>`).join('')}
</section>
<section class="card"><h2>When I delete a photo from the library</h2>
  <label style="display:flex;gap:10px"><input type="radio" name="missing" value="skip" ${SET.restoreMissing ? '' : 'checked'} style="margin-top:3px"><span>Leave it deleted<br><span class="muted" style="font-size:13px">Culled shots stay gone even while they are still on the card.</span></span></label>
  <label style="display:flex;gap:10px"><input type="radio" name="missing" value="restore" ${SET.restoreMissing ? 'checked' : ''} style="margin-top:3px"><span>Copy it again<br><span class="muted" style="font-size:13px">Treat the library as a mirror of the card.</span></span></label>
  <p class="faint" style="margin:0;font-size:13px">nivue never deletes, formats or changes anything on the camera.</p>
</section>
<section class="card" style="display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:10px 24px"><h2 style="grid-column:1/-1">Background</h2>
  <label style="display:flex;gap:10px;align-items:center"><input type="checkbox" id="f-login" ${SET.startAtLogin ? 'checked' : ''}> Start nivue when I sign in</label>
  <label style="display:flex;gap:10px;align-items:center">Look for the camera every
    <select class="field" id="f-interval" style="padding:6px 8px">${[[30, '30 seconds'], [60, 'minute'], [300, '5 minutes'], [900, '15 minutes']].map(([n, l]) => `<option value="${n}" ${SET.intervalSec === n ? 'selected' : ''}>${l}</option>`).join('')}</select></label>
</section>`;
};

// ---------- rendering ----------

function page() {
  const p = (location.hash || '#overview').slice(1);
  return v[p] && !['later'].includes(p) ? p : 'overview';
}

function renderNav(cur) {
  const s = ST.sync;
  document.getElementById('nav').innerHTML =
    `<div class="brand"><b>NIVUE</b><span>Camera companion</span></div>` +
    PAGES.map(([id, label, later]) => `<a href="#${id}" class="${id === cur ? 'on' : ''} ${later ? 'disabled' : ''}" ${id === cur ? 'aria-current="page"' : ''}>${I[id]}${label}${id === 'tasks' && s.toCopy > s.done ? `<span class="count">${s.toCopy - s.done}</span>` : ''}</a>`).join('') +
    `<div class="navfoot"><div><span class="dot" style="background:${ST.camera.online ? '#3E8E3A' : '#7A7A75'}"></span>${ST.camera.online ? esc(ST.camera.model) + ' connected' : 'No camera'}</div><div style="margin-top:2px">${STATE[s.state] || ''}</div></div>`;
}

function render() {
  if (!ST) return;
  const cur = page();
  renderNav(cur);
  const view = document.getElementById('view');
  if ((cur === 'settings' || cur === 'import') && view.dataset.page === cur) {
    // Keep the form the user is editing; only refresh the status strip.
    view.querySelector('.lcd').outerHTML = lcd();
    return;
  }
  view.dataset.page = cur;
  view.innerHTML = lcd() + v[cur]();
}

async function openSettings() {
  SET = await call('Settings');
  setMsg = '';
  await refreshPreview();
}

async function refreshPreview() {
  try {
    preview = await call('PreviewNames', SET.pattern);
    previewErr = '';
  } catch (e) {
    preview = [];
    previewErr = e.message || String(e);
  }
}

function readForm() {
  const q = (s) => document.querySelector(s);
  SET.library = q('#f-lib').value.trim();
  SET.backup = q('#f-backup').value.trim();
  SET.pattern = q('#f-pattern').value.trim();
  document.querySelectorAll('[data-kind]').forEach((el) => { SET.kinds[el.dataset.kind] = el.checked; });
  SET.restoreMissing = q('input[name=missing]:checked').value === 'restore';
  SET.startAtLogin = q('#f-login').checked;
  SET.autoCopy = q('input[name=auto]:checked').value === '1';
  SET.intervalSec = +q('#f-interval').value;
}

function rerender() {
  document.getElementById('view').dataset.page = '';
  render();
}
const rerenderSettings = rerender;

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-act]');
  if (!b) return;
  switch (b.dataset.act) {
    case 'pause': await call('Pause'); break;
    case 'resume': await call('Resume'); break;
    case 'syncnow': await call('SyncNow'); break;
    case 'openlib': call('OpenLibrary').catch(() => {}); break;
    case 'filter': FILTER = b.dataset.id; rerender(); break;
    case 'pick': {
      const sh = allShots().find((x) => x.id === b.dataset.id);
      if (!sh || !selectable(sh)) break;
      SEL.has(sh.id) ? SEL.delete(sh.id) : SEL.add(sh.id);
      importMsg = '';
      rerender();
      break;
    }
    case 'selshoot': {
      const s = CARD.shoots.find((x) => x.id === b.dataset.id);
      s?.shots.filter((sh) => selectable(sh) && sh.state !== 'excluded' && sh.state !== 'deleted').forEach((sh) => SEL.add(sh.id));
      rerender();
      break;
    }
    case 'clearsel': SEL.clear(); importMsg = ''; rerender(); break;
    case 'import': {
      const keys = allShots().filter((sh) => SEL.has(sh.id)).flatMap((sh) => sh.keys);
      try {
        await call('Import', keys);
        importMsg = `<span class="saved">${SEL.size} queued</span>`;
        SEL.clear();
        CARD = await call('Card');
      } catch (err) {
        importMsg = `<span class="err">${esc(err.message || err)}</span>`;
      }
      rerender();
      break;
    }
    case 'choose': {
      readForm();
      const dir = await call('ChooseFolder', 'Choose the library folder').catch(() => '');
      if (dir) { SET.library = dir; rerenderSettings(); }
      break;
    }
    case 'choosebackup': {
      readForm();
      const dir = await call('ChooseFolder', 'Choose the backup location').catch(() => '');
      if (dir) { SET.backup = dir; rerenderSettings(); }
      break;
    }
    case 'clearbackup': readForm(); SET.backup = ''; rerenderSettings(); break;
    case 'preset':
      readForm();
      SET.pattern = PRESETS[+b.dataset.id][1];
      await refreshPreview();
      rerenderSettings();
      break;
    case 'save':
      readForm();
      try {
        await call('SaveSettings', SET);
        SET_AUTO = SET.autoCopy;
        setMsg = '<span class="saved">Saved</span>';
      } catch (err) {
        setMsg = `<span class="err">${esc(err.message || err)}</span>`;
      }
      rerenderSettings();
      break;
  }
});

let previewTimer;
document.addEventListener('input', (e) => {
  if (e.target.id !== 'f-pattern') return;
  clearTimeout(previewTimer);
  previewTimer = setTimeout(async () => {
    readForm();
    await refreshPreview();
    const w = document.querySelector('.well');
    if (w) w.innerHTML = `<div class="faint" style="margin-bottom:6px">Preview</div>` + (previewErr ? `<div class="err">${esc(previewErr)}</div>` : preview.map((l) => `<div class="mono" style="padding:2px 0">${esc(l)}</div>`).join(''));
  }, 250);
});

window.addEventListener('hashchange', async () => {
  if (page() === 'settings') await openSettings();
  if (page() === 'import') CARD = await call('Card');
  render();
  document.getElementById('view').scrollTo(0, 0);
});

Events.On('card', async () => {
  CARD = await call('Card');
  if (page() === 'import') {
    const view = document.getElementById('view');
    const y = view.scrollTop;
    rerender();
    view.scrollTop = y;
  }
});

Events.On('status', (ev) => {
  ST = Array.isArray(ev.data) ? ev.data[0] : ev.data;
  render();
});

ST = await call('Status');
SET_AUTO = (await call('Settings')).autoCopy;
if (page() === 'settings') await openSettings();
if (page() === 'import') CARD = await call('Card');
render();
setInterval(() => { if (page() === 'overview') render(); }, 30000); // keep "ago" times fresh
