// Hand-off and hand-back modal sheets. All DOM uses el()/textContent only.
import { el } from './dom.js';

// busAgentsForHandoff filters contacts down to agentbus agents eligible for
// hand-off (excluding the current owner and current manager), live agents
// first then alphabetically.
export function busAgentsForHandoff(contacts, item) {
  const owner = item?.owner ?? '';
  const manager = item?.manager ?? '';
  const seen = new Set();
  const out = [];
  for (const c of (contacts ?? [])) {
    const name = String(c?.name ?? '').trim();
    if (!c?.bus || !name || seen.has(name) || name === owner || (manager && name === manager)) {
      continue;
    }
    seen.add(name);
    out.push({
      name,
      dead: c.liveness === 'dead',
      liveness: c.liveness ?? '',
      when: String(c.when ?? '').trim(),
    });
  }
  out.sort((a, b) => {
    if (a.dead !== b.dead) return a.dead ? 1 : -1;
    return a.name.localeCompare(b.name);
  });
  return out;
}

// openHandoffSheet picks a working agent from the agentbus name list.
export function openHandoffSheet({ item, contacts, onSubmit, restoreFocus }) {
  const agents = busAgentsForHandoff(contacts, item);
  const dlg = el('dialog', { class: 'sheet flag-sheet', 'aria-labelledby': 'handoff-title' });
  const err = el('p', { class: 'error', role: 'alert', hidden: true });
  const close = () => dlg.close();

  const header = el('h2', { id: 'handoff-title', text: `Hand off ${item.id} (currently ${item.owner || 'unknown'})` });
  const filterInput = el('input', {
    type: 'search',
    id: 'handoff-filter',
    placeholder: 'Filter agentbus agents',
    'aria-label': 'Filter agentbus agents',
    autocomplete: 'off',
  });
  const listEl = el('div', { class: 'handoff-list', role: 'radiogroup', 'aria-label': 'Working agent' });

  let selected = agents[0]?.name ?? '';

  const renderList = () => {
    const q = filterInput.value.trim().toLowerCase();
    const visible = agents.filter((a) => !q || a.name.toLowerCase().includes(q) || a.when.toLowerCase().includes(q));
    if (!visible.some((a) => a.name === selected)) {
      selected = visible[0]?.name ?? '';
    }
    listEl.replaceChildren();
    if (!visible.length) {
      listEl.append(el('p', { class: 'muted', text: agents.length ? 'No matching agents.' : 'No agentbus agents available.' }));
      return;
    }
    for (const a of visible) {
      const radio = el('input', {
        type: 'radio',
        name: 'handoff-agent',
        value: a.name,
        checked: a.name === selected ? 'checked' : false,
      });
      radio.addEventListener('change', () => { selected = a.name; err.hidden = true; });
      const detail = [a.dead ? '(dead)' : '', a.when].filter(Boolean).join(' · ');
      const label = el('label', { class: 'check-row' },
        radio,
        el('span', { text: detail ? `${a.name} — ${detail}` : a.name }));
      listEl.append(label);
    }
  };

  filterInput.addEventListener('input', renderList);
  renderList();

  const save = el('button', { type: 'button', class: 'primary', text: 'Hand off' });
  const cancel = el('button', { type: 'button', text: 'Cancel' });
  cancel.addEventListener('click', close);

  save.addEventListener('click', async () => {
    if (!selected) {
      err.textContent = 'Pick an agentbus agent.';
      err.hidden = false;
      return;
    }
    err.hidden = true;
    save.disabled = true;
    try {
      await onSubmit({ to: selected });
      close();
    } catch (e) {
      err.textContent = e?.data?.error ?? 'Could not hand off thread.';
      err.hidden = false;
      save.disabled = false;
    }
  });

  dlg.append(header, filterInput, listEl, err, el('div', { class: 'sheet-actions' }, save, cancel));
  dlg.addEventListener('close', () => { dlg.remove(); restoreFocus?.(); });
  document.body.append(dlg);
  dlg.showModal();
  filterInput.focus();
  return dlg;
}

// openReturnSheet hands a handed-off thread back to its manager with a summary.
export function openReturnSheet({ item, onSubmit, restoreFocus }) {
  const dlg = el('dialog', { class: 'sheet flag-sheet', 'aria-labelledby': 'return-title' });
  const err = el('p', { class: 'error', role: 'alert', hidden: true });
  const close = () => dlg.close();

  const header = el('h2', { id: 'return-title', text: `Return ${item.id} to ${item.manager}` });
  const ta = el('textarea', {
    id: 'return-summary',
    class: 'reply-text flag-note',
    rows: '3',
    maxlength: '4000',
    placeholder: `Summary for ${item.manager}`,
  });

  const save = el('button', { type: 'button', class: 'primary', text: 'Return to manager' });
  const cancel = el('button', { type: 'button', text: 'Cancel' });
  cancel.addEventListener('click', close);

  save.addEventListener('click', async () => {
    const summary = ta.value.trim() || `returned from ${item.owner} to ${item.manager}`;
    err.hidden = true;
    save.disabled = true;
    try {
      await onSubmit({ summary });
      close();
    } catch (e) {
      err.textContent = e?.data?.error ?? 'Could not return thread.';
      err.hidden = false;
      save.disabled = false;
    }
  });

  dlg.append(header, el('label', { for: 'return-summary', text: 'Summary' }), ta, err, el('div', { class: 'sheet-actions' }, save, cancel));
  dlg.addEventListener('close', () => { dlg.remove(); restoreFocus?.(); });
  document.body.append(dlg);
  dlg.showModal();
  ta.focus();
  return dlg;
}
