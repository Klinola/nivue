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
let PAIR = null;        // pairing dialog state, null when closed

const PAGES = [
  ['overview', 'Overview'], ['import', 'Import'], ['tasks', 'Activity'],
  ['library', 'Library', 'later'], ['camera', 'Nikon'], ['settings', 'Settings'],
];

const PRESETS = [
  ['By date', '{yyyy}/{yyyy}-{mm}-{dd}/{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}'],
  ['By month', '{yyyy}/{yyyy}-{mm}/{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}'],
  ['No subfolders', '{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}'],
];

// Settings rows for automatic sync file types; Video covers MOV and MP4.
const KIND_ROWS = [
  ['RAW', ['NEF'], ''],
  ['JPG', ['JPG'], 'Includes in-camera edits and resized images.'],
  ['HEIF (HLG)', ['HIF'], ''],
  ['Video', ['MOV', 'MP4'], 'Video files may take longer to transfer over Wi-Fi.'],
];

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

const plural = (n, one, many = one + 's') => `${n} ${n === 1 ? one : many}`;

function ago(iso) {
  if (!iso) return 'Never';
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
  return today ? 'Today at ' + t : d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' at ' + t;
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
  setup: 'Setup required', waiting: 'Waiting for Nikon', looking: 'Looking for Nikon', checking: 'Checking',
  scanning: 'Scanning card', syncing: 'Syncing', reconnecting: 'Reconnecting', idle: 'Up to date',
  partial: 'Completed with errors', paused: 'Paused', pairing: 'Pairing required', error: 'Sync failed',
};
const BUSY = new Set(['looking', 'checking', 'scanning', 'syncing', 'reconnecting']);
const BACKUP_STATE = { off: 'Off', waiting: 'Waiting', copying: 'Backing up', ok: 'Up to date', unavailable: 'Backup unavailable', problem: 'Backup failed' };
const FAIL_KIND = { transfer: 'Transfer failed', verification: 'Verification failed' };
const nikonName = () => ST.camera.model || 'Nikon';

// ---------- instruments ----------

function lcd() {
  const c = ST.camera, s = ST.sync;
  const slots = c.slots || [];
  const free = (i) => (slots[i] ? (slots[i].empty ? '----' : (slots[i].free / 1e9).toFixed(1) + 'G') : '----');
  const bars = c.battery < 0 || !c.online ? '' : [25, 50, 75, 100].map((t) => `<i class="${c.battery >= t - 12 ? '' : 'off'}"></i>`).join('');
  const count = s.toCopy ? `${String(s.done).padStart(3, '0')}/${String(s.toCopy).padStart(3, '0')}` : (s.found ? 'DONE' : '---');
  const rate = s.state === 'paused' ? 'PAUSE' : s.state === 'syncing' && s.rate ? (s.rate / 1e6).toFixed(1) + ' MB/s' : '--';
  return `<div class="lcd" role="status" aria-label="Nikon status">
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
  const c = ST.camera, s = ST.sync, card = ST.card, lib = ST.library, b = ST.backup;
  const busy = BUSY.has(s.state);
  const p = s.toCopy ? pct(s.bytesDone, s.bytesTotal) : (s.state === 'idle' ? 100 : 0);
  const slot = (sl) => sl.empty
    ? `<div class="kv"><span>${esc(sl.label)}</span><span class="faint">No card</span></div>`
    : `<div><div class="kv"><span>${esc(sl.label)}</span><span>${gb(sl.capacity - sl.free)} / ${gb(sl.capacity)}</span></div><div style="margin-top:10px">${bar(pct(sl.capacity - sl.free, sl.capacity))}</div></div>`;
  const handledAll = card.onCard > 0 && card.handled >= card.onCard;
  const safety = card.onCard === 0 ? 'Not yet verified' : !card.safe ? 'Not safe to format' : c.online ? 'Safe to format' : 'Verification required';
  return `
<div class="head"><div>${plate('Overview')}<p class="sub">Your Nikon, library and sync status at a glance.</p></div>
<div class="row" style="gap:10px">
  <button class="btn" data-act="syncnow" ${busy ? 'disabled' : ''}>Sync now</button>
  <button class="btn primary" data-act="${s.state === 'paused' ? 'resume' : 'pause'}">${s.state === 'paused' ? 'Resume' : 'Pause'}</button>
</div></div>
${s.state === 'setup' ? `<div class="notice">Choose a folder for your photo library. <a href="#settings">Open settings</a></div>` : ''}
${s.state === 'pairing' && !PAIR ? `<div class="notice row" style="align-items:center;justify-content:space-between"><span>Pairing required</span><button class="btn primary" data-act="pair">Pair Nikon</button></div>` : ''}
${s.state === 'error' ? `<div class="notice"><b>Sync failed</b><br>${esc(s.message)}</div>` : ''}
<section class="cards">
  <article class="card">
    <div class="kv" style="align-items:flex-start"><div><div class="label">Nikon</div><div class="big">${c.model ? esc(c.model) : 'No Nikon connected yet'}</div></div>
      ${c.model ? `<span class="pill ${c.online ? 'ok' : ''}">${c.online ? 'Connected' : 'Disconnected'}</span>` : ''}</div>
    ${c.online ? `
      <div><div class="kv"><span>Battery</span><span>${c.battery >= 0 ? c.battery + '%' : '--'}</span></div><div style="margin-top:10px">${bar(Math.max(0, c.battery))}</div></div>
      ${(c.slots || []).map(slot).join('')}`
    : `<p class="muted" style="margin:0;font-size:13px">Last seen ${esc(ago(c.lastSeen))}. Turn on your Nikon and select its “Connect to computer” profile.</p>`}
    <a href="#camera" style="font-size:13px">Nikon details</a>
  </article>
  <article class="card">
    <div class="kv" style="align-items:flex-start"><div><div class="label">Sync</div><div class="big">${STATE[s.state] || s.state}</div></div>
      ${s.toCopy ? `<span class="counter"><b>${s.done}</b><span>of ${s.toCopy}</span></span>` : ''}</div>
    <div class="dialwrap">${dial(p, 'Sync ' + p + '%')}
      <div style="display:flex;flex-direction:column;gap:6px;font-size:13px;min-width:150px">
        <div class="kv"><span>Copied</span><span>${s.toCopy ? size(s.bytesDone) + ' / ' + size(s.bytesTotal) : '--'}</span></div>
        <div class="kv"><span>Remaining</span><span>${s.state === 'syncing' ? eta(s) : '--'}</span></div>
        <div class="kv"><span>Rate</span><span>${s.state === 'syncing' && s.rate ? (s.rate / 1e6).toFixed(1) + ' MB/s' : '--'}</span></div>
        <div class="kv"><span>Next check</span><span>${s.state === 'paused' ? 'Paused' : busy ? 'Now' : s.nextCheck ? new Date(s.nextCheck).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '--'}</span></div>
      </div></div>
    ${s.current ? `<div class="well"><div class="faint">Copying</div><div class="mono">${esc(s.current.name)}</div><div style="margin-top:8px">${bar(pct(s.current.done, s.current.size), 'acc')}</div></div>` : ''}
    ${s.message && (s.state === 'reconnecting' || s.state === 'partial') ? `<div class="faint">${esc(s.message)}</div>` : ''}
    <a href="#tasks" style="font-size:13px">View activity</a>
  </article>
  <article class="card">
    <div><div class="label">Card safety</div><div class="big">${safety}</div></div>
    ${card.onCard ? `<ul class="checks">
      <li>${handledAll ? I.ok : I.warn}<span>In library: <b>${card.handled} of ${plural(card.onCard, 'file')}</b>${card.handled < card.onCard ? ` · ${card.onCard - card.handled} remaining` : ''}</span></li>
      ${card.excluded ? `<li>${I.warn}<span>${plural(card.excluded, 'file')} excluded from automatic sync.</span></li>` : ''}
      ${b.state === 'off'
        ? `<li>${I.warn}<span>A backup is required to verify card safety.</span></li>`
        : `<li>${card.backed >= card.handled && card.handled > 0 ? I.ok : I.warn}<span>Backed up: <b>${card.backed} of ${plural(card.handled, 'file')}</b>${b.state === 'unavailable' ? ' · Backup unavailable' : b.state === 'copying' ? ' · Backing up' : ''}</span></li>`}
      ${card.safe ? `<li>${I.ok}<span>All files from the last card scan have two verified copies. Check that no new files have been added before formatting the card.</span></li>` : ''}
    </ul>` : '<p class="muted" style="margin:0;font-size:13px">Card safety will be checked when your Nikon connects.</p>'}
    ${b.state === 'off' ? '<a href="#settings" style="font-size:13px">Set up backup</a>' : ''}
  </article>
</section>
<section class="row">
  <article class="card" style="flex:2 1 480px;min-width:0;gap:0">
    <div class="kv" style="margin-bottom:8px"><h2>Recent imports</h2><button class="btn" data-act="openlib" style="padding:5px 10px">Open folder</button></div>
    ${(lib.days || []).length ? lib.days.map((d) => `
      <div style="display:flex;align-items:center;gap:16px;padding:12px 0;border-top:1px solid var(--line);flex-wrap:wrap">
        <div class="frames">${(d.samples || []).map((x) => `<div class="fr"><img src="/thumb?p=${encodeURIComponent(x.path)}" alt="Photo taken at ${esc(x.time)}" loading="lazy"><span>${esc(x.time.replace(':', ' '))}</span></div>`).join('')}</div>
        <div style="flex:1 1 160px"><div style="font-weight:500">${dayLabel(d.date)}</div><div class="muted" style="font-size:13px">${plural(d.files, 'file')} · ${size(d.bytes)}</div></div>
      </div>`).join('') : '<div class="empty">No files in the library yet.</div>'}
  </article>
  <article class="card" style="flex:1 1 260px;min-width:0">
    <h2>Library</h2><div class="muted mono">${esc(lib.path || 'Not configured')}</div>
    <div class="row" style="gap:24px"><div class="stat"><div class="n">${lib.files}</div><div class="faint">Files</div></div><div class="stat"><div class="n">${gb(lib.bytes || 0)}</div><div class="faint">Disk usage</div></div></div>
    ${Object.entries(lib.byKind || {}).sort().map(([k, n]) => `<div class="kv"><span>${esc(k === 'NEF' ? 'RAW' : k)}</span><span>${n}</span></div>`).join('')}
  </article>
</section>`;
};

v.tasks = () => {
  const s = ST.sync;
  const rows = [];
  if (s.current) rows.push({ ...s.current, status: pct(s.current.done, s.current.size) + '%', p: pct(s.current.done, s.current.size) });
  for (const f of (s.queue || []).slice(0, 14)) rows.push({ ...f, status: rows.length === (s.current ? 1 : 0) ? 'Next' : 'Queued', p: 0 });
  const more = Math.max(0, (s.queue || []).length - 14);
  const line = [STATE[s.state] || s.state];
  if (s.toCopy) line.push(`${s.done} of ${s.toCopy}`);
  if (s.state === 'syncing' && s.rate) line.push((s.rate / 1e6).toFixed(1) + ' MB/s', eta(s) + ' remaining');
  const historyLine = (r) => !r.finished ? 'Interrupted'
    : r.copied ? `${r.copied} copied` + (r.failed ? `, ${r.failed} failed` : '')
    : r.found ? 'No new files' : 'Nikon disconnected';
  return `
<div class="head"><div>${plate('Activity')}<p class="sub">Active transfers, backups and sync history.</p></div>
<div class="row" style="gap:10px"><button class="btn" data-act="syncnow" ${BUSY.has(s.state) ? 'disabled' : ''}>Sync now</button>
<button class="btn primary" data-act="${s.state === 'paused' ? 'resume' : 'pause'}">${s.state === 'paused' ? 'Resume' : 'Pause'}</button></div></div>
<section class="card">
  <div style="font-size:14px;font-weight:500">${line.join(' · ')}</div>
  ${s.message && (s.state === 'reconnecting' || s.state === 'partial') ? `<div class="faint">${esc(s.message)}</div>` : ''}
  ${bar(s.toCopy ? pct(s.bytesDone, s.bytesTotal) : 0, 'acc thick')}
  <div class="row muted" style="gap:24px;font-size:13px"><span><b style="color:var(--text)">${s.done}</b> copied</span><span><b style="color:var(--text)">${Math.max(0, s.toCopy - s.done - s.failed)}</b> queued</span><span><b style="color:var(--text)">${s.failed}</b> failed</span><span><b style="color:var(--text)">${s.toCopy ? size(s.bytesDone) + ' of ' + size(s.bytesTotal) : '--'}</b></span></div>
</section>
<section class="row">
  <div class="card" style="flex:3 1 460px;min-width:0;padding:12px 20px">
    <h2 style="margin-top:6px">Transfer queue</h2>
    ${rows.length ? `<div style="overflow-x:auto"><table><thead><tr><th>File</th><th>Size</th><th style="width:36%">Progress</th></tr></thead><tbody>
      ${rows.map((r) => `<tr><td class="mono">${esc(r.name)}</td><td class="muted">${size(r.size)}</td><td><div style="display:flex;gap:8px;align-items:center"><div style="flex:1">${bar(r.p, 'acc')}</div><span class="faint" style="min-width:56px;text-align:right">${r.status}</span></div></td></tr>`).join('')}
    </tbody></table></div>${more ? `<div class="faint">+${more} more</div>` : ''}` : '<div class="empty">No pending transfers.</div>'}
  </div>
  <div style="flex:2 1 300px;min-width:0;display:flex;flex-direction:column;gap:16px">
    ${(s.problems || []).length ? `<div class="card" style="background:var(--warn-bg);border-color:var(--warn-line)">
      <h2>Failed transfers</h2>
      ${s.problems.map((f) => `<div><div class="mono" style="font-weight:500">${esc(f.name)}</div><div style="color:var(--warn-fg);font-size:13px">${FAIL_KIND[f.kind] || 'Transfer failed'}</div><div class="faint mono">${esc(f.error)}</div></div>`).join('')}
      <p style="margin:0;color:var(--warn-fg);font-size:13px">Partial transfers are preserved and will resume during the next sync.</p>
      <div><button class="btn primary" data-act="syncnow">Retry now</button></div>
    </div>` : ''}
    ${backupCard()}
    <div class="card" style="gap:0"><h2 style="margin-bottom:8px">Sync history</h2>
      ${(ST.runs || []).length ? ST.runs.map((r) => `<div class="kv" style="padding:8px 0;border-top:1px solid var(--line)"><span style="color:var(--text)">${when(r.started)}</span><span class="muted" style="font-family:inherit;font-size:13px">${historyLine(r)}</span></div>`).join('') : '<div class="empty">No sync history yet.</div>'}
    </div>
  </div>
</section>`;
};

function backupCard() {
  const b = ST.backup;
  if (b.state === 'off') return `<div class="card"><div class="kv"><h2>Backup</h2><span class="pill">Not configured</span></div><a href="#settings" style="font-size:13px">Set up backup</a></div>`;
  const bad = b.state === 'problem' || b.state === 'unavailable';
  return `<div class="card" ${bad ? 'style="background:var(--warn-bg);border-color:var(--warn-line)"' : ''}>
    <div class="kv" style="font-size:14px"><h2>Backup</h2><span class="pill ${b.state === 'ok' ? 'ok' : b.state === 'copying' ? 'busy' : ''}">${BACKUP_STATE[b.state] || b.state}</span></div>
    <div class="muted mono">${esc(b.target)}</div>
    <div class="kv"><span>Backed up</span><span>${b.backed} of ${plural(b.total, 'file')}</span></div>
    ${b.state === 'copying' ? `${bar(pct(b.bytesDone, b.bytes), 'acc')}<div class="faint">${b.done + 1} of ${b.toCopy} · <span class="mono">${esc(b.current)}</span></div>` : ''}
    ${b.message ? `<div style="font-size:13px;color:var(--warn-fg)">${esc(b.message)}</div>` : ''}
    ${(b.failed || []).slice(0, 5).map((f) => `<div><div class="mono">${esc(f.name)}</div><div class="err">${esc(f.error)}</div>${f.detail ? `<div class="faint mono" style="white-space:pre-line">${esc(f.detail)}</div>` : ''}</div>`).join('')}
    ${b.last ? `<div class="faint">Last checked ${esc(when(b.last))}</div>` : ''}
  </div>`;
}

v.camera = () => {
  const c = ST.camera;
  const clock = c.clock ? new Date(c.clock) : null;
  const drift = clock ? Math.round((clock - Date.now()) / 1000) : null;
  return `
<div class="head"><div>${plate('Nikon')}<p class="sub">Device status and information for your Nikon.</p></div>${c.model ? `<span class="pill ${c.online ? 'ok' : ''}">${esc(c.model)} ${c.online ? 'connected' : 'disconnected'}</span>` : ''}</div>
${c.model ? '' : '<div class="notice">No Nikon connected yet.</div>'}
<section class="gauge">
  <div class="card" style="align-items:flex-start"><div class="label">Battery</div>${meter(c.online ? c.battery : -1, 'Battery ' + c.battery + '%')}<div class="faint">${c.online && c.battery >= 0 ? c.battery + '%' : 'Unavailable while disconnected'}</div></div>
  ${(c.slots || []).map((sl) => `<div class="card"><div class="label">${esc(sl.label)}</div><div class="big">${sl.empty ? 'Empty' : gb(sl.free) + ' free'}</div><div class="faint">${sl.empty ? 'No card' : 'of ' + gb(sl.capacity)}</div></div>`).join('')}
  <div class="card"><div class="label">Body</div><div class="big">${esc(c.model || '--')}</div><div class="faint">Serial number ${esc(c.serial || '--')}</div></div>
</section>
<section class="row">
  <div class="card" style="flex:1 1 360px">
    <h2>Camera clock</h2>
    <div class="kv"><span>Camera time</span><span>${clock ? clock.toLocaleString() : '--'}</span></div>
    ${drift !== null && Math.abs(drift) > 30 ? `<div class="muted" style="font-size:13px">The camera clock differs from your computer by approximately ${Math.abs(drift)} s. Capture timestamps may differ accordingly.</div>` : ''}
    <div class="row" style="gap:10px"><button class="btn" data-act="syncnow" ${c.online ? '' : 'disabled'}>Refresh</button><button class="btn" disabled title="Not yet available.">Set camera clock</button></div>
  </div>
  <div class="card" style="flex:1 1 360px">
    <h2>Pairing</h2>
    <p class="muted" style="margin:0;font-size:13px">Each “Connect to computer” profile requires a one-time pairing.</p>
    <div><button class="btn" data-act="pair">Pair Nikon</button></div>
  </div>
</section>`;
};

v.later = (title, what) => `
<div class="head"><div>${plate(title)}<p class="sub">${what}</p></div></div>
<div class="notice">Library browsing is not yet available. Access imported files directly from your library folder.</div>`;
const STATE_TAG = { new: 'New', library: 'In library', deleted: 'Removed', excluded: 'Excluded', picked: 'Queued' };
const STATE_TIP = {
  new: 'Not yet imported into the library.', library: 'Already imported into the library.',
  deleted: 'Removed from the library. The original remains on your Nikon.',
  excluded: 'Excluded from automatic sync by your file type preferences.', picked: 'Waiting to be imported.',
};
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
  const head = `<div class="head"><div>${plate('Import')}<p class="sub">Browse your memory card and select shots to import${SET_AUTO ? ', or let automatic sync import new files' : ''}.</p></div>
    <div class="faint" style="font-size:13px">${CARD?.ready ? 'Last scanned ' + esc(ago(CARD.read)) : ''}</div></div>`;
  if (!CARD) return head + '<div class="empty">Loading…</div>';
  if (!CARD.ready) return head + '<div class="notice">Turn on your Nikon and select its “Connect to computer” profile to scan the card.</div>';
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
  <div class="row" style="align-items:baseline;gap:12px"><h2>${shootTitle(s)}</h2><span class="muted" style="font-size:13px">${plural(s.shots.length, 'shot')}${s.new ? ` · ${s.new} new` : ''}</span>
    ${s.shots.some(selectable) ? `<button data-act="selshoot" data-id="${esc(s.id)}" style="margin-left:auto;background:none;border:none;color:var(--accent);cursor:pointer;font-size:13px">Select all new</button>` : ''}</div>
  <div class="film"><span class="edge">NIVUE 400 ▸ ${esc(s.id.slice(4, 8))}</span><div class="thumbs">
  ${s.shots.map((sh) => {
    const on = SEL.has(sh.id), t = new Date(sh.time);
    const time = t.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    const isMovie = /MOV|MP4/.test(sh.kinds);
    return `<button class="tile ${on ? 'sel' : ''}" data-act="pick" data-id="${esc(sh.id)}" aria-pressed="${on}" ${selectable(sh) ? '' : 'aria-disabled="true"'} aria-label="${esc(kindLabel(sh.kinds))} ${sh.shutter ? 'shot ' + sh.shutter : ''} at ${time}, ${STATE_TAG[sh.state]}">
      <div class="img" style="background:#1A1A19;opacity:${sh.state === 'library' && !on ? 0.55 : 1}">
        ${isMovie ? '<span class="movie">VIDEO</span>' : `<img src="/cardthumb?k=${encodeURIComponent(sh.thumb)}" alt="" loading="lazy">`}
        <span class="imprint">${time.replace(':', ' ')}</span></div>
      <span class="tag l">${sh.derived ? 'Edited' : esc(kindLabel(sh.kinds))}</span>
      <span class="tag r ${sh.state === 'new' ? 'new' : ''}" title="${STATE_TIP[sh.state]}">${STATE_TAG[sh.state]}</span>
      <div class="cap"><span class="fr">${sh.shutter ? '▸ ' + sh.shutter : '▸ —'}</span><span>${size(sh.size)}</span></div>
    </button>`;
  }).join('')}
  </div></div>
</section>`).join('') : '<div class="card muted">No matching shots.</div>'}
<div class="dock">
  <div style="flex:1 1 260px;min-width:0"><div style="font-weight:500">${sel.length ? `${sel.length} selected · ${size(selBytes)}` : 'No shots selected'}</div>
    <div class="muted mono">To ${esc(ST.library.path || 'the library')}</div></div>
  ${importMsg}
  <button class="btn" data-act="clearsel" ${sel.length ? '' : 'disabled'}>Clear selection</button>
  <button class="btn primary" data-act="import" ${sel.length ? '' : 'disabled'}>Import selected</button>
</div>`;
};
v.library = () => v.later('Library', 'Browse, cull and rate your photographs.');

v.settings = () => {
  if (!SET) return `<div class="head"><div>${plate('Settings')}</div></div><div class="empty">Loading…</div>`;
  const preset = PRESETS.findIndex(([, p]) => p === SET.pattern);
  const radio = (name, value, checked, title, desc) => `<label style="display:flex;gap:10px"><input type="radio" name="${name}" value="${value}" ${checked ? 'checked' : ''} style="margin-top:3px"><span>${title}<br><span class="muted" style="font-size:13px">${desc}</span></span></label>`;
  return `
<div class="head"><div>${plate('Settings')}<p class="sub">Library, backup and sync preferences.</p></div>
<div class="row" style="gap:10px;align-items:center">${setMsg}<button class="btn primary" data-act="save">Save</button></div></div>
<section class="card"><h2>Library folder</h2>
  <div class="row" style="gap:10px;align-items:center"><input class="field mono" id="f-lib" style="flex:1 1 320px" value="${esc(SET.library)}" aria-label="Library folder" placeholder="Choose a folder"><button class="btn" data-act="choose">Browse…</button></div>
  <p class="muted" style="margin:0;font-size:13px">Existing files are recognized and will not be copied again. nivue stores its library state in the .nivue folder, allowing you to move or rename your library.</p>
</section>
<section class="card"><h2>Backup</h2>
  <div class="row" style="gap:10px;align-items:center"><input class="field mono" id="f-backup" style="flex:1 1 320px" value="${esc(SET.backup)}" aria-label="Backup location" placeholder="Off"><button class="btn" data-act="choosebackup">Browse…</button><button class="btn" data-act="clearbackup" ${SET.backup ? '' : 'disabled'}>Turn off</button></div>
  <p class="muted" style="margin:0;font-size:13px">Store a second copy on an external drive or network storage. Files retain the same folder structure and file names and are verified after copying. Both copies must be verified before a card is marked safe to format.</p>
</section>
<section class="card"><h2>Folder structure and file naming</h2>
  <div class="row" style="gap:8px" role="radiogroup" aria-label="Preset">${PRESETS.map(([l], i) => `<button class="chip ${i === preset ? 'on' : ''}" role="radio" aria-checked="${i === preset}" data-act="preset" data-id="${i}">${l}</button>`).join('')}</div>
  <label class="muted" style="font-size:13px;display:flex;flex-direction:column;gap:6px"><span><span style="color:var(--text)">Naming pattern</span> · Use / to separate folders. File extensions are added automatically.</span>
    <input class="field mono" id="f-pattern" value="${esc(SET.pattern)}"></label>
  <div class="row" style="gap:6px;font-size:12px;align-items:center"><span class="faint">Available fields</span>${['{yyyy}', '{mm}', '{dd}', '{HH}', '{MM}', '{SS}', '{shutter}', '{serial}', '{kind}'].map((t) => `<code style="padding:3px 8px;border-radius:2px;background:#232321">${t}</code>`).join('')}</div>
  <div class="well"><div class="faint" style="margin-bottom:6px">Preview</div>${previewErr ? `<div class="err">${esc(previewErr)}</div>` : preview.map((l) => `<div class="mono" style="padding:2px 0">${esc(l)}</div>`).join('')}</div>
</section>
<section class="card"><h2>Import mode</h2>
  ${radio('auto', '1', SET.autoCopy, 'Automatic sync', 'Automatically import new files whenever your Nikon connects to the network.')}
  ${radio('auto', '0', !SET.autoCopy, 'Manual import', 'Select shots to import from the Import page. Memory cards are still scanned automatically.')}
</section>
<section class="card" style="gap:0"><h2 style="margin-bottom:8px">Automatic sync file types</h2>
  ${KIND_ROWS.map(([label, kinds, note]) => `<label class="row" style="align-items:center;gap:12px;padding:8px 0;border-top:1px solid var(--line)"><input type="checkbox" data-kinds="${kinds.join(',')}" ${kinds.some((k) => SET.kinds[k]) ? 'checked' : ''}><b style="width:110px;font-weight:500">${label}</b><span class="muted" style="font-size:13px">${note}</span></label>`).join('')}
</section>
<section class="card"><h2>When files are removed from the library</h2>
  ${radio('missing', 'skip', !SET.restoreMissing, 'Keep removed', 'Do not automatically reimport removed files, even if they remain on your Nikon.')}
  ${radio('missing', 'restore', SET.restoreMissing, 'Reimport', 'Import removed files from your Nikon again during automatic sync.')}
  <p class="faint" style="margin:0;font-size:13px">nivue never deletes or modifies files on your Nikon, and never formats your memory cards.</p>
</section>
<section class="card" style="display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:10px 24px"><h2 style="grid-column:1/-1">Background</h2>
  <label style="display:flex;gap:10px;align-items:center"><input type="checkbox" id="f-login" ${SET.startAtLogin ? 'checked' : ''}> Launch nivue at sign-in</label>
  <label style="display:flex;gap:10px;align-items:center">Check for Nikon every
    <select class="field" id="f-interval" style="padding:6px 8px">${[[30, '30 seconds'], [60, '1 minute'], [300, '5 minutes'], [900, '15 minutes']].map(([n, l]) => `<option value="${n}" ${SET.intervalSec === n ? 'selected' : ''}>${l}</option>`).join('')}</select></label>
</section>`;
};

// ---------- pairing ----------

function renderModal() {
  const m = document.getElementById('modal');
  if (!PAIR) { m.innerHTML = ''; return; }
  const p = PAIR;
  let body = '', actions = '';
  switch (p.step) {
    case 'intro':
      body = `<p class="muted" style="margin:0">Connect your Nikon to nivue.</p><p style="margin:0;font-size:13px">On your Nikon, open “Connect to computer” and start pairing.</p>`;
      actions = `<button class="btn" data-act="paircancel">Cancel</button><button class="btn primary" data-act="pairstart">Pair Nikon</button>`;
      break;
    case 'searching':
      body = `<p style="margin:0">Looking for Nikon</p><p class="faint" style="margin:0">Pairing…</p>`;
      actions = `<button class="btn" data-act="paircancel">Cancel</button>`;
      break;
    case 'notfound':
      body = `<p style="margin:0">No Nikon found</p><p class="muted" style="margin:0;font-size:13px">On your Nikon, open “Connect to computer” and start pairing.</p>`;
      actions = `<button class="btn" data-act="paircancel">Cancel</button><button class="btn primary" data-act="pairstart">Try again</button>`;
      break;
    case 'code':
      body = `<p style="margin:0">Nikon detected · ${esc(p.model || 'Nikon')}</p><p class="muted" style="margin:0;font-size:13px">Make sure this code matches the one displayed on your Nikon.</p><div class="code" aria-label="Code ${esc(p.code)}">${esc(p.code)}</div>`;
      actions = `<button class="btn" data-act="paircancel">Cancel</button><button class="btn primary" data-act="pairconfirm">Pair Nikon</button>`;
      break;
    case 'pairing':
      body = `<p style="margin:0">Pairing…</p>`;
      break;
    case 'paired':
      body = `<p style="margin:0">Nikon paired</p>`;
      actions = `<button class="btn primary" data-act="pairclose">OK</button>`;
      break;
    default:
      body = `<p style="margin:0">Pairing failed</p>${p.error ? `<p class="err" style="margin:0">${esc(p.error)}</p>` : ''}`;
      actions = `<button class="btn" data-act="paircancel">Cancel</button><button class="btn primary" data-act="pairstart">Try again</button>`;
  }
  m.innerHTML = `<div class="modal-back"><div class="modal" role="dialog" aria-modal="true" aria-labelledby="pair-title">
    <h2 id="pair-title">Pair your Nikon</h2>${body}<div class="actions">${actions}</div></div></div>`;
  m.querySelector('.btn.primary, .btn')?.focus();
}

async function pairAct(act) {
  switch (act) {
    case 'pair': PAIR = { step: 'intro' }; break;
    case 'pairstart':
      PAIR = { step: 'searching' }; renderModal();
      PAIR = await call('PairStart').catch((e) => ({ step: 'failed', error: e.message || String(e) }));
      break;
    case 'pairconfirm':
      PAIR = { ...PAIR, step: 'pairing' }; renderModal();
      PAIR = await call('PairConfirm').catch((e) => ({ step: 'failed', error: e.message || String(e) }));
      if (PAIR.step === 'paired') call('SyncNow');
      break;
    case 'paircancel': await call('PairCancel').catch(() => {}); PAIR = null; break;
    case 'pairclose': PAIR = null; break;
  }
  renderModal();
  rerender();
}

// ---------- rendering ----------

function page() {
  const p = (location.hash || '#overview').slice(1);
  return v[p] && !['later'].includes(p) ? p : 'overview';
}

function renderNav(cur) {
  const s = ST.sync;
  document.getElementById('nav').innerHTML =
    `<div class="brand"><img src="logo.png" alt=""><div><b>NI<span class="v">V</span>UE</b><span>Made for Nikon</span></div></div>` +
    PAGES.map(([id, label, later]) => `<a href="#${id}" class="${id === cur ? 'on' : ''} ${later ? 'disabled' : ''}" ${id === cur ? 'aria-current="page"' : ''}>${I[id]}${label}${id === 'tasks' && s.toCopy > s.done ? `<span class="count">${s.toCopy - s.done}</span>` : ''}</a>`).join('') +
    `<div class="navfoot"><div><span class="dot" style="background:${ST.camera.online ? '#3E8E3A' : '#7A7A75'}"></span>${esc(nikonName())} ${ST.camera.online ? 'connected' : 'disconnected'}</div><div style="margin-top:2px">${STATE[s.state] || ''}</div></div>`;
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
  document.querySelectorAll('[data-kinds]').forEach((el) => el.dataset.kinds.split(',').forEach((k) => { SET.kinds[k] = el.checked; }));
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
  if (b.dataset.act.startsWith('pair')) { pairAct(b.dataset.act); return; }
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
        importMsg = `<span class="saved">${plural(SEL.size, 'shot')} queued for import.</span>`;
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
      const dir = await call('ChooseFolder', 'Choose library folder').catch(() => '');
      if (dir) { SET.library = dir; rerenderSettings(); }
      break;
    }
    case 'choosebackup': {
      readForm();
      const dir = await call('ChooseFolder', 'Choose backup location').catch(() => '');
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

document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && PAIR && PAIR.step !== 'pairing' && PAIR.step !== 'searching') pairAct('paircancel');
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
