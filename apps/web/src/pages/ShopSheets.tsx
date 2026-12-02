// The two sheets of the shopping list: edit one item, and quick entry (a
// spoken or typed sentence → the changes, reviewed before anything is done).
import { useCallback, useEffect, useId, useRef, useState, type FormEvent } from 'react';
import { createPortal } from 'react-dom';
import type { ShopItem, ShopPlan, Shopping } from '@control/model';
import { Icon, Pict, cx } from '@control/ui';
import { pushToast } from '../lib/actions';
import { record, type Recording } from '../lib/agenda';
import { aisleName, applyPlan, deleteItem, errText, onList, parseText, sendVoice, updateItem } from '../lib/shopping';

function useEscape(close: () => void) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') close(); };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [close]);
}

/* ---------- one item ---------- */

export function ItemSheet({ list, item, onClose }: { list: Shopping; item: ShopItem; onClose: () => void }) {
  const [name, setName] = useState(item.name);
  const [qty, setQty] = useState(item.qty ?? '');
  const [aisle, setAisle] = useState(item.aisle ?? '');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [confirmDel, setConfirmDel] = useState(false);
  const id = useId();
  const dialog = useRef<HTMLDivElement>(null);
  const close = useCallback(() => { if (!busy) onClose(); }, [busy, onClose]);
  useEscape(close);
  useEffect(() => { dialog.current?.focus(); }, []);

  const save = async (ev: FormEvent) => {
    ev.preventDefault();
    if (!name.trim()) { setErr('Donne un nom à l’article.'); return; }
    const p: Parameters<typeof updateItem>[1] = {};
    if (name.trim() !== item.name) p.name = name;
    if (qty.trim() !== (item.qty ?? '')) p.qty = qty;
    if (aisle && aisle !== (item.aisle ?? '')) p.aisle = aisle;
    if (Object.keys(p).length === 0) { onClose(); return; }
    setBusy(true); setErr('');
    try {
      await updateItem(item.id, p);
      pushToast({ title: 'Article modifié', tone: 'ok' });
      onClose();
    } catch (e) {
      setErr(errText(e));
      setBusy(false);
    }
  };

  const remove = async () => {
    if (!confirmDel) { setConfirmDel(true); setTimeout(() => setConfirmDel(false), 5000); return; }
    setBusy(true);
    try {
      await deleteItem(item.id);
      pushToast({ title: 'Retiré de la liste', tone: 'ok' });
      onClose();
    } catch (e) {
      setErr(errText(e));
      setBusy(false);
    }
  };

  const node = (
    <div className="scrim" onClick={close} role="presentation">
      <div ref={dialog} tabIndex={-1} className="sheet -form" role="dialog" aria-modal="true" aria-labelledby={`${id}-t`} onClick={(e) => e.stopPropagation()}>
        <div className="sheet-head">
          <Pict icon="cart" size="l" state="on" />
          <div>
            <div className="sheet-t" id={`${id}-t`}>Modifier l’article</div>
            <div className="sheet-d">{[aisleName(list, item.aisle), item.addedBy && `ajouté par ${item.addedBy}`].filter(Boolean).join(' · ')}</div>
          </div>
        </div>
        <form className="form" onSubmit={save} noValidate>
          <div className="field-row shop-fields">
            <div className="field">
              <label className="field-l" htmlFor={`${id}-n`}>Article</label>
              <input id={`${id}-n`} className="input" value={name} onChange={(e) => setName(e.target.value)} maxLength={80} autoComplete="off" aria-invalid={!!err && !name.trim()} />
            </div>
            <div className="field">
              <label className="field-l" htmlFor={`${id}-q`}>Quantité</label>
              <input id={`${id}-q`} className="input" value={qty} onChange={(e) => setQty(e.target.value)} maxLength={30} placeholder="2, 500 g…" autoComplete="off" />
            </div>
          </div>
          <div className="field" role="group" aria-labelledby={`${id}-a`}>
            <span className="field-l" id={`${id}-a`}>Rayon</span>
            <div className="cal-pick shop-aisles">
              {list.aisles.map((a) => <button key={a.id} type="button" aria-pressed={aisle === a.id} onClick={() => setAisle(a.id)}>{a.name}</button>)}
            </div>
            <span className="form-note">Le rayon choisi est retenu pour la prochaine fois.</span>
          </div>
          {err && <div className="form-err" role="alert">{err}</div>}
          <div className="form-acts">
            <button type="button" className={cx('btn', confirmDel ? '-danger' : '-icon')} onClick={() => void remove()} disabled={busy} aria-label={confirmDel ? 'Confirmer : retirer de la liste' : 'Retirer de la liste'}>
              <Icon name="trash" />{confirmDel && 'Retirer ?'}
            </button>
            <button type="button" className="btn" onClick={close} disabled={busy}>Annuler</button>
            <button type="submit" className="btn -primary" disabled={busy}>{busy ? '…' : 'Enregistrer'}</button>
          </div>
        </form>
      </div>
    </div>
  );
  return createPortal(node, document.body);
}

/* ---------- quick entry ---------- */

export type QuickOpen = { recording: Recording } | { text: string };

type Phase = 'listening' | 'thinking' | 'review' | 'error';

export function QuickSheet({ list, open, onClose, onApplied }: { list: Shopping; open: QuickOpen; onClose: () => void; onApplied?: () => void }) {
  const [phase, setPhase] = useState<Phase>('recording' in open ? 'listening' : 'thinking');
  const [plan, setPlan] = useState<ShopPlan | null>(null);
  const [skipAdd, setSkipAdd] = useState<Set<number>>(new Set());
  const [skipRm, setSkipRm] = useState<Set<number>>(new Set());
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState(false);
  const [level, setLevel] = useState(0);
  const [elapsed, setElapsed] = useState(0);
  const recRef = useRef<Recording | null>(null);
  const id = useId();

  const got = useCallback((p: ShopPlan) => {
    setPlan(p); setSkipAdd(new Set()); setSkipRm(new Set()); setPhase('review');
  }, []);

  const follow = useCallback(async (r: Recording) => {
    recRef.current = r;
    r.watch(setLevel, setElapsed);
    setErr(''); setPhase('listening');
    let blob: Blob;
    try {
      blob = await r.done;
    } catch (e) {
      recRef.current = null;
      if ((e as Error).message === 'annulé') { onClose(); return; }
      setErr(errText(e)); setPhase('error');
      return;
    }
    recRef.current = null;
    setPhase('thinking');
    try {
      got((await sendVoice(blob)).plan);
    } catch (e) {
      setErr(errText(e)); setPhase('error');
    }
  }, [got, onClose]);

  const again = async () => {
    setErr('');
    try {
      void follow(await record());
    } catch (e) {
      setErr(errText(e)); setPhase('error');
    }
  };

  const liveRef = useRef(true);
  const understand = useCallback((text: string) => {
    setErr(''); setPhase('thinking');
    parseText(text).then((r) => { if (liveRef.current) got(r.plan); }).catch((e) => { if (liveRef.current) { setErr(errText(e)); setPhase('error'); } });
  }, [got]);

  useEffect(() => {
    liveRef.current = true;
    if ('recording' in open) void follow(open.recording);
    else understand(open.text);
    return () => { liveRef.current = false; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // stop the mic if the sheet goes away mid-recording
  useEffect(() => () => recRef.current?.cancel(), []);

  const close = useCallback(() => { if (!busy) { recRef.current?.cancel(); onClose(); } }, [busy, onClose]);
  useEscape(close);

  const adds = plan?.add.filter((_, i) => !skipAdd.has(i)) ?? [];
  const rms = plan?.remove.filter((_, i) => !skipRm.has(i)) ?? [];
  const n = adds.length + rms.length;
  const addNote = (w: { name: string; qty?: string; aisle?: string }) => {
    const there = onList(list, w.name);
    if (!there) return aisleName(list, w.aisle);
    return w.qty && w.qty !== there.qty ? `Déjà sur la liste · quantité : ${w.qty}` : 'Déjà sur la liste';
  };
  const flip = (set: Set<number>, i: number) => { const s = new Set(set); if (s.has(i)) s.delete(i); else s.add(i); return s; };

  const confirm = async () => {
    if (!n) return;
    setBusy(true); setErr('');
    try {
      const res = await applyPlan({ add: adds, remove: rms });
      pushToast({ title: res.message, tone: 'ok' });
      onApplied?.();
      onClose();
    } catch (e) {
      setErr(errText(e));
      setBusy(false);
    }
  };

  const sec = Math.floor(elapsed / 1000);
  const node = (
    <div className="scrim" onClick={close} role="presentation">
      <div className="sheet -form" role="dialog" aria-modal="true" aria-labelledby={`${id}-t`} onClick={(e) => e.stopPropagation()}>
        <div className="sheet-head">
          <Pict icon={'recording' in open ? 'mic' : 'sparkles'} size="l" state="on" />
          <div>
            <div className="sheet-t" id={`${id}-t`}>{'recording' in open ? 'Dicter la liste' : 'Comprendre la phrase'}</div>
            <div className="sheet-d">Rien n’est changé avant ta confirmation.</div>
          </div>
        </div>

        {phase === 'listening' && (
          <div className="listen" aria-live="polite">
            <button type="button" className="mic -l is-rec" style={{ ['--lvl' as string]: level.toFixed(2) }} onClick={() => recRef.current?.stop()} aria-label="Terminer l’enregistrement"><Icon name="stop" /></button>
            <div className="listen-t">Je t’écoute…</div>
            <div className="listen-s">« Du lait, deux baguettes, enlève le café » · {sec} s</div>
            <button type="button" className="btn -ghost" onClick={() => recRef.current?.cancel()}>Annuler</button>
          </div>
        )}
        {phase === 'thinking' && (
          <div className="listen" aria-live="polite" aria-busy="true">
            <span className="thinking" aria-hidden="true"><i /><i /><i /></span>
            <div className="listen-s">Je range ta liste…</div>
          </div>
        )}

        {phase === 'review' && plan && (
          <>
            {plan.transcript && <div className="heard"><Icon name={'recording' in open ? 'mic' : 'sparkles'} size="s" /><span>Compris : <q>{plan.transcript}</q></span></div>}
            {plan.add.length === 0 && plan.remove.length === 0 && (
              <div className="shop-empty -s"><Pict icon="help" size="l" />Je n’ai trouvé aucun article dans cette phrase.<small>Essaie « il faut du lait et des œufs ».</small></div>
            )}
            {plan.add.length > 0 && (
              <div>
                <div className="sheet-sec">À ajouter</div>
                <div className="list">
                  {plan.add.map((w, i) => (
                    <button key={`a${i}`} type="button" className={cx('row shop-pick', skipAdd.has(i) && 'is-skipped')} aria-pressed={!skipAdd.has(i)} onClick={() => setSkipAdd((s) => flip(s, i))}>
                      <span className="shop-check" aria-hidden="true"><Icon name={skipAdd.has(i) ? 'plus' : 'check'} /></span>
                      <span><span className="row-name">{w.name}{w.qty && <span className="shop-qty"> · {w.qty}</span>}</span><span className="row-sub">{addNote(w)}</span></span>
                    </button>
                  ))}
                </div>
              </div>
            )}
            {plan.remove.length > 0 && (
              <div>
                <div className="sheet-sec">À retirer</div>
                <div className="list">
                  {plan.remove.map((name, i) => (
                    <button key={`r${i}`} type="button" className={cx('row shop-pick -rm', skipRm.has(i) && 'is-skipped')} aria-pressed={!skipRm.has(i)} onClick={() => setSkipRm((s) => flip(s, i))}>
                      <span className="shop-check" aria-hidden="true"><Icon name={skipRm.has(i) ? 'plus' : 'minus'} /></span>
                      <span><span className="row-name">{name}</span><span className="row-sub">{onList(list, name) ? 'Sur la liste' : 'Pas sur la liste : rien à retirer'}</span></span>
                    </button>
                  ))}
                </div>
              </div>
            )}
            {(plan.add.length > 0 || plan.remove.length > 0) && <span className="form-note">Touche une ligne pour l’écarter.</span>}
          </>
        )}

        {err && <div className="form-err" role="alert">{err}</div>}

        {(phase === 'review' || phase === 'error') && (
          <div className="sheet-acts">
            {phase === 'error'
              ? <button type="button" className="btn" onClick={() => ('recording' in open ? void again() : understand(open.text))}><Icon name={'recording' in open ? 'mic' : 'sparkles'} />Réessayer</button>
              : <button type="button" className="btn" onClick={close} disabled={busy}>Annuler</button>}
            {phase === 'review'
              ? <button type="button" className="btn -primary" onClick={() => void confirm()} disabled={busy || n === 0}>{busy ? '…' : n === 0 ? 'Rien à faire' : `Appliquer (${n})`}</button>
              : <button type="button" className="btn" onClick={close}>Fermer</button>}
          </div>
        )}
      </div>
    </div>
  );
  return createPortal(node, document.body);
}
