// Shopping list: API calls, with the change shown at once on this screen.
// The server publishes the new list to every screen (SSE « home »), so the
// optimistic patch is only there until that arrives; on an error the list
// is fetched again.
import type { Home, ShopItem, ShopPlan, ShopResult, Shopping } from '@control/model';
import { api, HOME_KEY, queryClient } from './api';
import { pushToast } from './actions';

type Patch = Partial<Pick<ShopItem, 'name' | 'qty' | 'aisle' | 'done'>>;
type Saved = { ok: boolean; message?: string; item?: ShopItem; merged?: boolean };

const enc = encodeURIComponent;

/** Applies f to home.shopping in the cache (this screen only). */
function patchList(f: (s: Shopping) => Shopping) {
  queryClient.setQueryData<Home>(HOME_KEY, (h) => (h?.shopping ? { ...h, shopping: f(h.shopping) } : h));
}

function refetch() {
  void queryClient.invalidateQueries({ queryKey: HOME_KEY });
}

export const addItem = (name: string, qty = '', aisle = '') =>
  api<Saved>('/api/shopping/items', { method: 'POST', body: JSON.stringify({ name, qty, aisle }) });

export const updateItem = (id: string, p: Patch) =>
  api<Saved>(`/api/shopping/items/${enc(id)}`, { method: 'PATCH', body: JSON.stringify(p) });

export const deleteItem = (id: string) => api<Saved>(`/api/shopping/items/${enc(id)}`, { method: 'DELETE' });

export const clearDone = () => api<{ ok: boolean; message: string; removed: number }>('/api/shopping/clear-done', { method: 'POST' });

export const applyPlan = (p: Pick<ShopPlan, 'add' | 'remove'>) =>
  api<{ ok: boolean; message: string; result: ShopResult }>('/api/shopping/apply', { method: 'POST', body: JSON.stringify(p) });

export const parseText = (text: string) => api<{ plan: ShopPlan }>('/api/shopping/parse', { method: 'POST', body: JSON.stringify({ text }) });

export const sendVoice = (audio: Blob) =>
  api<{ plan: ShopPlan }>('/api/shopping/voice', { method: 'POST', body: audio, headers: { 'Content-Type': audio.type || 'audio/webm' } });

/** Tick or untick an item: shown at once, put back if the server refuses. */
export async function toggle(item: ShopItem) {
  const done = !item.done;
  patchList((s) => ({ ...s, items: s.items.map((it) => (it.id === item.id ? { ...it, done, doneAt: done ? new Date().toISOString() : undefined } : it)) }));
  try {
    await updateItem(item.id, { done });
  } catch (e) {
    refetch();
    pushToast({ title: done ? 'Article non coché' : 'Article non décoché', detail: errText(e), tone: 'error' });
  }
}

/** Remove the items already bought: gone at once, back if the server refuses. */
export async function emptyCart() {
  patchList((s) => ({ ...s, items: s.items.filter((it) => !it.done) }));
  try {
    const res = await clearDone();
    pushToast({ title: res.message, tone: 'ok' });
  } catch (e) {
    refetch();
    pushToast({ title: 'Liste non vidée', detail: errText(e), tone: 'error' });
  }
}

/**
 * What the add bar sends: « lait » adds one item, « lait, œufs; pain » adds
 * three (one write). Returns the toast to show.
 */
export async function quickAdd(text: string): Promise<string> {
  const names = text.split(/[,;\n]+/).map((s) => s.trim()).filter(Boolean);
  if (names.length === 0) return '';
  if (names.length === 1) {
    const res = await addItem(names[0]);
    return res.message ?? 'Ajouté à la liste';
  }
  const res = await applyPlan({ add: names.map((name) => ({ name })), remove: [] });
  return res.message;
}

export function errText(e: unknown): string {
  if (e && typeof e === 'object' && 'body' in e) {
    const b = (e as { body: { error?: string; detail?: string } }).body;
    return [b.error, b.detail].filter(Boolean).join(' · ');
  }
  if (e instanceof DOMException && (e.name === 'NotAllowedError' || e.name === 'SecurityError')) return 'Micro refusé : autorise-le dans les réglages du navigateur pour cette adresse.';
  if (e instanceof DOMException && e.name === 'NotFoundError') return 'Aucun micro trouvé sur cet appareil.';
  return e instanceof Error ? e.message : 'Erreur';
}

/** Items to buy, grouped by aisle in shop order; « à ranger » (no aisle) first. */
export function byAisle(s: Shopping): Array<{ id: string; name: string; items: ShopItem[] }> {
  const todo = s.items.filter((it) => !it.done);
  const known = new Set(s.aisles.map((a) => a.id));
  const groups: Array<{ id: string; name: string; items: ShopItem[] }> = [];
  const loose = todo.filter((it) => !it.aisle || !known.has(it.aisle));
  if (loose.length) groups.push({ id: '', name: 'À ranger', items: loose });
  for (const a of s.aisles) {
    const items = todo.filter((it) => it.aisle === a.id);
    if (items.length) groups.push({ id: a.id, name: a.name, items });
  }
  return groups;
}

/**
 * Same as Key in server/internal/shopping: case, accents, spaces and a simple
 * plural aside, a final « é » kept apart (« pâté » is not « pâtes »).
 */
export function keyOf(name: string): string {
  return name.toLocaleLowerCase('fr').split(/\s+/).filter(Boolean).map((w) => {
    if ([...w].length > 3 && /[sx]$/.test(w)) w = w.slice(0, -1);
    const acute = w.endsWith('é');
    w = w.normalize('NFD').replace(/[\u0300-\u036f]/g, '').replace(/œ/g, 'oe').replace(/æ/g, 'ae').replace(/ß/g, 'ss').replace(/’/g, "'");
    return acute ? `${w}~` : w;
  }).join(' ');
}

/** The item still to buy with this name, if any (same rule as the server). */
export function onList(s: Shopping, name: string): ShopItem | undefined {
  const k = keyOf(name);
  return s.items.find((it) => !it.done && keyOf(it.name) === k);
}

/** A typed text that reads like a sentence (« il faut du lait et des œufs ») rather than names. */
export function looksLikeSentence(text: string): boolean {
  const t = text.trim().toLocaleLowerCase('fr');
  if (/[,;]/.test(t)) return /\b(enl[eè]ve|retire|plus besoin)\b/.test(t);
  return /^(il (me |nous )?faut|ajoute|rajoute|ach[eè]te|prends?|on a besoin)\b/.test(t) || /\b(et|enl[eè]ve|retire|plus besoin)\b/.test(t) || t.split(/\s+/).length > 5;
}

export function aisleName(s: Shopping, id?: string): string {
  return s.aisles.find((a) => a.id === id)?.name ?? 'À ranger';
}
