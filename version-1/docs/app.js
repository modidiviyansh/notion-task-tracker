// WASP team dashboard: reads the encrypted Notion export, writes via Apps Script.
const SYNC_URL = 'https://script.google.com/macros/s/AKfycbypiRNXo_Xhd6JSuMOH1oX9XwBQcqLd_tLM-Z-Z6IyU2i25JegDm4OTmtQvF-ja3ZYk_g/exec';
const EMAIL_KEY = 'wasp_email', PENDING_KEY = 'wasp_pending_tasks', PENDING_TTL = 24 * 60 * 60 * 1000;
const STATUSES = ['Backlog', 'To Do', 'In Progress', 'In Review', 'Done'];
const PRIORITIES = ['P1 - Urgent', 'P2 - High', 'P3 - Medium', 'P4 - Low'];

const $ = id => document.getElementById(id);
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const store = {
  get: k => { try { return localStorage.getItem(k) || ''; } catch { return ''; } },
  set: (k, v) => { try { v ? localStorage.setItem(k, v) : localStorage.removeItem(k); } catch { /* private mode */ } }
};

const state = { tasks: [], generated: '', view: 'focus', filter: '', person: '', query: '', openId: '', email: '' };

// ---------------------------------------------------------------- access + data
const bytes = b64 => Uint8Array.from(atob(b64), c => c.charCodeAt(0));
const open_ = (key, box) => crypto.subtle.decrypt({ name: 'AES-GCM', iv: bytes(box.iv) }, key, bytes(box.data));

// Returns the dataset if this email unlocks one of the wrapped keys, else null.
async function decrypt(blob, email) {
  const material = await crypto.subtle.importKey('raw', new TextEncoder().encode(email), 'PBKDF2', false, ['deriveKey']);
  for (const box of blob.keys) {
    const wrapper = await crypto.subtle.deriveKey(
      { name: 'PBKDF2', hash: 'SHA-256', salt: bytes(box.salt), iterations: blob.iterations },
      material, { name: 'AES-GCM', length: 256 }, false, ['decrypt']);
    let raw;
    try { raw = await open_(wrapper, box); } catch { continue; }
    const key = await crypto.subtle.importKey('raw', raw, 'AES-GCM', false, ['decrypt']);
    return JSON.parse(new TextDecoder().decode(await open_(key, blob)));
  }
  return null;
}

async function load(email) {
  const locked = await fetch('data.enc.json', { cache: 'no-store' });
  if (locked.ok) return decrypt(await locked.json(), email);
  // Local development only: the deployed site never ships plaintext.
  const plain = await fetch('data.json', { cache: 'no-store' });
  if (!plain.ok) throw new Error('No dataset has been published yet.');
  return plain.json();
}

async function signIn(email) {
  email = email.trim().toLowerCase();
  $('gate-error').textContent = '';
  try {
    const data = await load(email);
    if (!data) {
      store.set(EMAIL_KEY, '');
      $('gate-error').textContent = 'That email is not on the team list.';
      return;
    }
    state.email = email;
    store.set(EMAIL_KEY, email);
    state.tasks = data.tasks || [];
    state.generated = data.generated_at || '';
    mergePending();
    document.body.classList.remove('locked');
    render();
  } catch (e) {
    $('gate-error').textContent = 'Could not load the board. Check your connection and try again.';
    console.error(e);
  }
}

async function send(payload) {
  const resp = await fetch(SYNC_URL, { method: 'POST', body: JSON.stringify({ ...payload, email: state.email }), redirect: 'follow' });
  let data;
  try { data = await resp.json(); } catch { throw new Error('Notion sync did not answer correctly.'); }
  if (data.status !== 'success') throw new Error(data.message || data.text || 'Notion rejected the request.');
  return data;
}

// New tasks are remembered until the next export includes them.
const pending = () => { try { return JSON.parse(store.get(PENDING_KEY) || '[]'); } catch { return []; } };
function remember(tasks) {
  store.set(PENDING_KEY, JSON.stringify(pending().concat(tasks.map(t => ({ ...t, _at: Date.now() })))));
  state.tasks.unshift(...tasks);
}
function mergePending() {
  const ids = new Set(state.tasks.map(t => t.id.replace(/-/g, '')));
  const titles = new Set(state.tasks.map(t => t.title.trim().toLowerCase()));
  const keep = pending().filter(t => Date.now() - t._at < PENDING_TTL && !ids.has(String(t.id).replace(/-/g, '')) &&
    !(String(t.id).startsWith('sub_') && titles.has(t.title.trim().toLowerCase())));
  store.set(PENDING_KEY, keep.length ? JSON.stringify(keep) : '');
  state.tasks.unshift(...keep);
}

// ---------------------------------------------------------------- derived facts
const today = () => new Date().toLocaleDateString('en-CA');
const isDate = d => /^\d{4}-\d{2}-\d{2}/.test(d || '');
const isOpen = t => t.status !== 'Done' && t.status !== 'Archived';
const deadline = t => [t.due_date, t.end_date].filter(isDate).map(d => d.slice(0, 10)).sort()[0] || '';
const isLate = t => isOpen(t) && deadline(t) !== '' && deadline(t) < today();
const owners = t => (t.assignees || []).filter(n => n && n !== 'Unassigned');
const shippedRecently = t => t.status === 'Done' && isDate(t.completed_at) && Date.now() - new Date(t.completed_at) < 7 * 864e5;
const code = p => (p || '').slice(0, 2);
const label = p => (p || '').split(' - ')[1] || 'No priority';
const day = d => d ? new Date(d + 'T00:00').toLocaleDateString(undefined, { day: 'numeric', month: 'short' }) : '—';

const STATS = [
  { id: 'late', text: 'Slipping', test: isLate, alert: true },
  { id: 'unowned', text: 'Need an owner', test: t => isOpen(t) && !owners(t).length },
  { id: 'open', text: 'Open', test: isOpen },
  { id: 'shipped', text: 'Shipped this week', test: shippedRecently }
];

function visible() {
  const stat = STATS.find(s => s.id === state.filter);
  const q = state.query.toLowerCase();
  return state.tasks.filter(t =>
    (!stat || stat.test(t)) &&
    (!state.person || owners(t).includes(state.person)) &&
    (!q || `${t.title} ${owners(t).join(' ')} ${t.status}`.toLowerCase().includes(q)))
    .sort((a, b) => (a.priority || 'P9').localeCompare(b.priority || 'P9') || (deadline(a) || '9').localeCompare(deadline(b) || '9'));
}

// ---------------------------------------------------------------- rendering
const dot = t => `<i class="dot ${code(t.priority)}" title="${esc(label(t.priority))}"></i>`;
const who = t => esc(owners(t).join(', ') || 'No owner');
const due = t => `<span class="meta ${isLate(t) ? 'late' : ''}">${day(deadline(t))}</span>`;
const row = t => `<button class="row" data-id="${esc(t.id)}">${dot(t)}<span class="name">${esc(t.title)}</span>
  <span class="meta status">${esc(t.status)}</span><span class="meta owner">${who(t)}</span>${due(t)}</button>`;
const group = (title, items) => items.length ? `<div class="group"><h3>${esc(title)} <span>${items.length}</span></h3><div class="rows">${items.map(row).join('')}</div></div>` : '';
const empty = text => `<div class="empty">${text}</div>`;

const VIEWS = {
  focus(tasks) {
    if (state.filter === 'shipped') return group('Shipped this week', tasks) || empty('Nothing shipped in the last 7 days.');
    const open = tasks.filter(isOpen);
    return (group('Slipping', open.filter(isLate)) +
      PRIORITIES.map(p => group(label(p), open.filter(t => !isLate(t) && t.priority === p))).join('') +
      group('No priority', open.filter(t => !isLate(t) && !PRIORITIES.includes(t.priority)))) || empty('All clear. Nothing open matches.');
  },
  board(tasks) {
    return `<div class="board">${STATUSES.map(s => {
      const all = tasks.filter(t => t.status === s);
      const shown = s === 'Done' ? all.slice(0, 8) : all;
      return `<div class="col"><h3>${s} <span>${all.length}</span></h3>${shown.map(t => `<button class="card" data-id="${esc(t.id)}">
        <span>${esc(t.title)}</span><footer>${dot(t)}<span class="meta">${who(t)}</span>${due(t)}</footer></button>`).join('')}</div>`;
    }).join('')}</div>`;
  },
  team(tasks) {
    const names = [...new Set(tasks.flatMap(owners))].sort().concat('');
    return `<div class="team">${names.map(n => {
      const mine = tasks.filter(t => n ? owners(t).includes(n) : !owners(t).length);
      const late = mine.filter(isLate).length, open = mine.filter(isOpen).length, done = mine.filter(t => t.status === 'Done').length;
      const pct = x => `<i style="width:${mine.length ? x / mine.length * 100 : 0}%"></i>`;
      return `<button class="member" data-person="${esc(n)}"><strong>${esc(n || 'No owner')}</strong>
        <span class="bar">${pct(late)}${pct(open - late)}${pct(done)}</span><span class="meta">${open} open · ${late} slipping · ${done} done</span></button>`;
    }).join('')}</div>`;
  }
};

const people = () => [...new Set(state.tasks.flatMap(owners))].sort();

function render() {
  $('stats').innerHTML = STATS.map(s => {
    const n = state.tasks.filter(s.test).length;
    return `<button class="stat ${state.filter === s.id ? 'on' : ''} ${s.alert && n ? 'alert' : ''}" data-stat="${s.id}" aria-pressed="${state.filter === s.id}"><b>${n}</b><span>${s.text}</span></button>`;
  }).join('');
  $('people').innerHTML = people().map(n => `<button class="chip ${state.person === n ? 'on' : ''}" data-chip="${esc(n)}">${esc(n)}</button>`).join('');
  document.querySelectorAll('#tabs button').forEach(b => b.classList.toggle('on', b.dataset.view === state.view));
  $('view').innerHTML = VIEWS[state.view](visible());
  const at = new Date(state.generated.replace(' UTC', 'Z').replace(' ', 'T'));
  $('updated').textContent = isNaN(at) ? '' : `Synced from Notion ${at.toLocaleString(undefined, { day: 'numeric', month: 'short', hour: 'numeric', minute: '2-digit' })}`;
}

let toastTimer;
function toast(text) {
  $('toast').textContent = text;
  $('toast').classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $('toast').classList.remove('show'), 4000);
}

// ---------------------------------------------------------------- task drawer
function parseNotesIntoSubtasksClient(parentTitle, text) {
  const lines = text.split('\n').map(l => l.trim()).filter(l => l.length > 0);
  const subtasks = [];
  let currentPillar = "Execution";
  let totalHours = 0.0;

  const hoursRegex = /(\d+(?:\.\d+)?)\s*(?:h|hr|hrs|hours)\b/i;
  const prioRegex = /\b(P1|P2|P3|P4|Urgent|High|Medium|Low)\b/i;

  const podKeywords = {
    frontend: "Frontend", ui: "Frontend", ux: "Frontend", web: "Frontend", client: "Frontend",
    backend: "Backend", api: "Backend", database: "Backend", db: "Backend", sql: "Backend",
    design: "Design", figma: "Design", video: "Design", motion: "Design",
    qa: "QA & Security", security: "QA & Security", test: "QA & Security", audit: "QA & Security",
    devops: "DevOps & Infra", infra: "DevOps & Infra", cloud: "DevOps & Infra", docker: "DevOps & Infra",
    product: "Product", spec: "Product", ops: "Operations & Chores"
  };

  for (let line of lines) {
    if (/^(?:#+\s*)?(?:major\s+pillars?|implementation\s+plan|notes?)\s*:?$/i.test(line)) {
      continue;
    }

    let isPillarHeader = false;
    if (line.startsWith('#')) {
      isPillarHeader = true;
      currentPillar = line.replace(/^#+\s*/, '').trim();
    } else if (/^(?:pillar|phase|milestone|section)\s*\d*[:\s-]/i.test(line)) {
      isPillarHeader = true;
      currentPillar = line.replace(/^(?:pillar|phase|milestone|section)\s*\d*[:\s-]\s*/i, '').trim();
    } else if (/^\d+[\.:\)]\s*[A-Za-z]/.test(line) && !hoursRegex.test(line) && !line.startsWith('-')) {
      isPillarHeader = true;
      currentPillar = line.replace(/^\d+[\.:\)]\s*/, '').trim();
    }

    if (isPillarHeader) continue;

    const bulletMatch = line.match(/^(?:[-*•]\s*(?:\[[\sx]\]\s*)?|\d+[\.)]\s*)(.*)$/);
    const rawText = bulletMatch ? bulletMatch[1].trim() : line;
    if (!rawText) continue;

    const hrsMatch = rawText.match(hoursRegex);
    const hours = hrsMatch ? parseFloat(hrsMatch[1]) : 2.5;
    totalHours += hours;

    let prio = "P2 - High";
    const prMatch = rawText.match(prioRegex);
    if (prMatch) {
      const p = prMatch[1].toLowerCase();
      if (p.includes('p1') || p.includes('urgent')) prio = "P1 - Urgent";
      else if (p.includes('p2') || p.includes('high')) prio = "P2 - High";
      else if (p.includes('p3') || p.includes('medium')) prio = "P3 - Medium";
      else if (p.includes('p4') || p.includes('low')) prio = "P4 - Low";
    }

    let pod = "Backend";
    const lower = rawText.toLowerCase();
    for (let k in podKeywords) {
      if (new RegExp('\\b' + k + '\\b').test(lower)) {
        pod = podKeywords[k];
        break;
      }
    }

    // Separate clean title from acceptance criteria using em-dash '—', '--', or ':'
    let criteria = "";
    let rawTitle = rawText;
    if (rawText.includes("—")) {
      const parts = rawText.split("—");
      rawTitle = parts[0].trim();
      criteria = parts.slice(1).join("—").trim();
    } else if (rawText.includes(" -- ")) {
      const parts = rawText.split(" -- ");
      rawTitle = parts[0].trim();
      criteria = parts.slice(1).join(" -- ").trim();
    } else if (rawText.includes(":") && !/https?:\/\//i.test(rawText)) {
      const parts = rawText.split(":");
      rawTitle = parts[0].trim();
      criteria = parts.slice(1).join(":").trim();
    }

    let cleanTitle = rawTitle.replace(/[\(\[].*?[\)\]]/g, '').trim();
    cleanTitle = cleanTitle.replace(/\s+/g, ' ').replace(/^[-:\s•]+|[-:\s•]+$/g, '');
    if (!cleanTitle) cleanTitle = rawTitle.slice(0, 45).trim();

    criteria = criteria.replace(/[\(\[].*?[\)\]]/g, '').trim();
    if (!criteria) criteria = `Verified implementation of ${cleanTitle} under ${currentPillar}.`;

    let comp = "⭐⭐ 2 - Simple";
    if (hours <= 2.0) comp = "⭐ 1 - Trivial";
    else if (hours <= 4.0) comp = "⭐⭐ 2 - Simple";
    else comp = "⭐⭐⭐ 3 - Moderate";

    subtasks.push({
      title: cleanTitle,
      short_title: cleanTitle,
      estimated_hours: hours,
      priority: prio,
      team: pod,
      complexity: comp,
      pillar: currentPillar,
      acceptance_criteria: criteria
    });
  }

  let parentComp = "⭐⭐ 2 - Simple";
  if (totalHours >= 25.0) parentComp = "⭐⭐⭐⭐⭐ 5 - Epic";
  else if (totalHours >= 15.0) parentComp = "⭐⭐⭐⭐ 4 - Complex";
  else if (totalHours >= 6.0) parentComp = "⭐⭐⭐ 3 - Moderate";
  else if (totalHours >= 3.0) parentComp = "⭐⭐ 2 - Simple";
  else parentComp = "⭐ 1 - Trivial";

  return {
    parent_title: parentTitle,
    total_hours: Math.round(totalHours * 10) / 10,
    parent_complexity: parentComp,
    subtasks: subtasks,
    raw_notes: text
  };
}

const OUTLINE = `1. Plan
- Define scope and done criteria (2h, Product, P2) — Owner signs off the written scope

2. Build
- First working version (4h, Backend, P2) — Main flow works end to end

3. Ship
- Test and release (2h, QA & Security, P3) — Released and checked by the owner`;

function openDrawer(id) {
  const t = state.tasks.find(x => x.id === id);
  if (!t) return;
  state.openId = id;
  const link = /^https:\/\//.test(t.url || '') ? `<a class="btn primary" href="${esc(t.url)}" target="_blank" rel="noopener">Open in Notion ↗</a>` : '';
  $('drawer').innerHTML = `
    <button class="btn" data-close>Close <kbd>Esc</kbd></button>
    <h2>${esc(t.title)}</h2>
    <dl><dt>Status</dt><dd>${esc(t.status)}</dd><dt>Priority</dt><dd>${dot(t)} ${esc(label(t.priority))}</dd>
      <dt>Owner</dt><dd>${who(t)}</dd><dt>Due</dt><dd>${due(t)}</dd></dl>
    <div class="actions">${link}</div>
    <h3>Break into subtasks</h3>
    <textarea id="notes" rows="10" placeholder="One line per subtask, starting with -&#10;- Draft the brief (2h, P2) — what done looks like"></textarea>
    <div class="actions">
      <button class="btn" data-act="outline">Use outline</button>
      <button class="btn" data-act="ai">Draft with AI</button>
      <button class="btn" data-act="preview">Preview</button>
    </div>
    <div id="preview"></div>
    <details><summary>AI settings</summary>
      <input type="password" id="gemini" placeholder="Gemini API key (stays in this browser)" value="${esc(store.get('gemini_api_key'))}">
    </details>`;
  $('drawer').classList.add('open');
}
const closeDrawer = () => { state.openId = ''; $('drawer').classList.remove('open'); };

let plan = null;
function preview() {
  const t = state.tasks.find(x => x.id === state.openId);
  plan = { ...parseNotesIntoSubtasksClient(t.title, $('notes').value.trim()), parent_id: t.id };
  $('preview').innerHTML = plan.subtasks.length
    ? `<ol>${plan.subtasks.map(s => `<li><strong>${esc(s.title)}</strong><div class="meta">${s.estimated_hours}h · ${esc(label(s.priority))} · ${esc(s.team)}</div></li>`).join('')}</ol>
       <div class="actions"><button class="btn primary" data-act="create">Create ${plan.subtasks.length} subtasks (${plan.total_hours}h)</button></div>`
    : '<p class="meta">Add lines starting with “-” to preview subtasks.</p>';
}

async function draftWithAI(button) {
  const key = $('gemini').value.trim();
  if (!key) { $('drawer').querySelector('details').open = true; return toast('Add a Gemini API key under AI settings.'); }
  store.set('gemini_api_key', key);
  const title = state.tasks.find(x => x.id === state.openId).title;
  const parentTitle = title;
  const prompt = `You are a Principal Software Architect and Technical Lead.
Break down the project deliverable into a clean, modular, and professional engineering plan.

Deliverable: "${parentTitle}"

Format your response strictly using this Markdown template (do NOT wrap in code blocks):

Major Pillars:

1. <Pillar 1 Name>
- <Subtask Title> (<hours>h, <Pod>, <Priority>) — <Crisp Acceptance Criteria / Definition of Done>
- <Subtask Title> (<hours>h, <Pod>, <Priority>) — <Crisp Acceptance Criteria / Definition of Done>

2. <Pillar 2 Name>
- <Subtask Title> (<hours>h, <Pod>, <Priority>) — <Crisp Acceptance Criteria / Definition of Done>
- <Subtask Title> (<hours>h, <Pod>, <Priority>) — <Crisp Acceptance Criteria / Definition of Done>

3. <Pillar 3 Name>
- <Subtask Title> (<hours>h, <Pod>, <Priority>) — <Crisp Acceptance Criteria / Definition of Done>

Strict Guidelines for Senior-Engineer Quality:
1. Subtask Title MUST be 3 to 6 words maximum. Keep it clean and punchy (e.g. 'Visitor Schema & NDA Models', NOT 'Design visitor log database models, NDA agreements and migration scripts').
2. NEVER prefix or repeat the parent deliverable name in the subtask title.
3. Estimated hours must be realistic: between 1.5h and 4.0h each (e.g., 2h, 2.5h, 3.5h).
4. Pod MUST be one of: Backend, Frontend, DevOps & Infra, Design, QA & Security, Product.
5. Priority MUST be one of: P1, P2, P3, P4.
6. Acceptance criteria after the em-dash '—' must be exactly one clear, technical sentence stating what makes it Done.
7. Provide 4 to 6 total subtasks across 2 to 3 major pillars.`;
  button.disabled = true;
  try {
    const resp = await fetch('https://generativelanguage.googleapis.com/v1beta/models/gemini-flash-latest:generateContent', {
      method: 'POST', headers: { 'Content-Type': 'application/json', 'x-goog-api-key': key },
      body: JSON.stringify({ contents: [{ parts: [{ text: prompt }] }] })
    });
    const text = (await resp.json()).candidates?.[0]?.content?.parts?.[0]?.text;
    if (!resp.ok || !text) throw new Error();
    $('notes').value = text.replace(/^```(?:markdown)?\s*/i, '').replace(/\s*```$/, '').trim();
    preview();
  } catch {
    toast('AI draft failed. Check the key, or use the outline.');
  } finally {
    button.disabled = false;
  }
}

async function createSubtasks(button) {
  button.disabled = true;
  button.textContent = 'Creating…';
  try {
    const result = await send({
      action: 'create_subtasks', parent_id: plan.parent_id, parent_title: plan.parent_title,
      subtasks: plan.subtasks.map(s => ({ title: s.title, priority: s.priority, complexity: s.complexity, estimated_hours: s.estimated_hours, team: s.team, acceptance_criteria: `[${s.pillar}] ${s.acceptance_criteria}` }))
    });
    remember(plan.subtasks.map((s, i) => ({ id: `sub_${Date.now()}_${i}`, title: s.title, priority: s.priority, status: 'To Do', assignees: [], due_date: '' })));
    closeDrawer();
    render();
    toast(`Created ${result.created_count || plan.subtasks.length} subtasks in Notion.`);
  } catch (e) {
    button.disabled = false;
    button.textContent = 'Try again';
    toast(e.message);
  }
}

// ---------------------------------------------------------------- new task
function newTask() {
  const current = $('f-owner').value;
  $('f-owner').innerHTML = '<option value="Unassigned">No owner</option>' + people().map(n => `<option>${esc(n)}</option>`).join('');
  if (current) $('f-owner').value = current;
  if (!$('f-due').value) $('f-due').value = new Date(Date.now() + 2 * 864e5).toLocaleDateString('en-CA');
  $('task-dialog').showModal();
  $('f-title').focus();
}

async function createTask(event) {
  event.preventDefault();
  const task = {
    title: $('f-title').value.trim(), priority: $('f-priority').value, complexity: $('f-size').value,
    assignee: $('f-owner').value, dueDate: $('f-due').value, notes: $('f-notes').value.trim() || 'Raised from the team dashboard'
  };
  if (!task.title) return;
  $('f-submit').disabled = true;
  try {
    const result = await send({ action: 'create_task', task });
    remember([{ id: result.id, url: result.url, title: task.title, priority: task.priority, status: 'To Do', assignees: [task.assignee], due_date: task.dueDate }]);
    $('task-form').reset();
    $('task-dialog').close();
    render();
    toast(result.assignee_warning || 'Task created in Notion.');
  } catch (e) {
    toast(e.message);
  } finally {
    $('f-submit').disabled = false;
  }
}

// ---------------------------------------------------------------- events
function setTheme(theme) { document.documentElement.dataset.theme = theme; }
setTheme(store.get('wasp_theme') || (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'));

$('gate-form').addEventListener('submit', e => { e.preventDefault(); signIn($('gate-email').value); });
$('signout').addEventListener('click', () => { store.set(EMAIL_KEY, ''); location.reload(); });
$('theme').addEventListener('click', () => {
  const next = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
  setTheme(next);
  store.set('wasp_theme', next);
});
$('search').addEventListener('input', e => { state.query = e.target.value.trim(); render(); });
$('new-task').addEventListener('click', newTask);
$('f-cancel').addEventListener('click', () => $('task-dialog').close());
$('task-form').addEventListener('submit', createTask);

document.addEventListener('click', e => {
  const el = e.target.closest('button');
  if (!el) return;
  const d = el.dataset;
  if (d.view) { state.view = d.view; render(); }
  else if (d.stat) {
    state.filter = state.filter === d.stat ? '' : d.stat;
    if (state.filter === 'shipped') state.view = 'focus';
    render();
  }
  else if ('chip' in d) { state.person = state.person === d.chip ? '' : d.chip; render(); }
  else if ('person' in d) {
    state.person = d.person;
    state.filter = d.person ? '' : 'unowned';
    state.view = 'focus';
    render();
  }
  else if (d.id) openDrawer(d.id);
  else if ('close' in d) closeDrawer();
  else if (d.act === 'outline') { $('notes').value = OUTLINE; preview(); }
  else if (d.act === 'preview') preview();
  else if (d.act === 'ai') draftWithAI(el);
  else if (d.act === 'create') createSubtasks(el);
});

document.addEventListener('keydown', e => {
  if (document.body.classList.contains('locked') || $('task-dialog').open) return;
  if (e.key === 'Escape') return closeDrawer();
  if (e.metaKey || e.ctrlKey || e.altKey || /INPUT|TEXTAREA|SELECT/.test(document.activeElement.tagName)) return;
  if (e.key === '/') { e.preventDefault(); $('search').focus(); }
  else if (e.key.toLowerCase() === 'n') { e.preventDefault(); newTask(); }
  else if ('123'.includes(e.key)) { state.view = ['focus', 'board', 'team'][e.key - 1]; render(); }
});

if (store.get(EMAIL_KEY)) signIn(store.get(EMAIL_KEY));
