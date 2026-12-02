import { useRef, useState } from 'react';
import type { Home, ShopItem } from '@control/model';
import { Icon, Pict, cx, plural } from '@control/ui';
import { pushToast } from '../lib/actions';
import { micSupported, record } from '../lib/agenda';
import { byAisle, emptyCart, errText, looksLikeSentence, quickAdd, toggle } from '../lib/shopping';
import { ItemSheet, QuickSheet, type QuickOpen } from './ShopSheets';

export function ShoppingPage({ home }: { home: Home }) {
  const list = home.shopping;
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [editing, setEditing] = useState<ShopItem | null>(null);
  const [quick, setQuick] = useState<QuickOpen | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);
  const input = useRef<HTMLInputElement>(null);

  if (!list) {
    return (
      <div className="page shop">
        <header className="dash-top hrow"><div className="greet"><h1>Courses</h1></div></header>
        <div className="shop-empty"><Pict icon="cart" size="l" />Liste de courses indisponible<small>Le serveur n’a pas pu ouvrir son dossier d’état.</small></div>
      </div>
    );
  }

  const todo = list.items.filter((it) => !it.done);
  const done = list.items.filter((it) => it.done);
  const groups = byAisle(list);
  const canTalk = list.input.audio && micSupported();
  const micWhy = list.input.audio && !window.isSecureContext ? 'Le micro demande une adresse en HTTPS (ou l’app installée).' : '';

  const add = async () => {
    const t = text.trim();
    if (!t || busy) return;
    // a sentence goes to the model (reviewed before anything changes), not in as one item
    if (list.input.text && looksLikeSentence(t)) { setQuick({ text: t }); return; }
    setBusy(true);
    try {
      const msg = await quickAdd(t);
      setText('');
      if (msg && msg !== 'Ajouté à la liste') pushToast({ title: msg, tone: 'ok' });
    } catch (e) {
      pushToast({ title: 'Article non ajouté', detail: errText(e), tone: 'error' });
    } finally {
      setBusy(false);
      input.current?.focus(); // the keyboard stays up for the next item
    }
  };

  // the mic starts recording inside the tap (Safari), then the sheet shows it
  const talk = async () => {
    try {
      setQuick({ recording: await record() });
    } catch (e) {
      pushToast({ title: 'Micro indisponible', detail: errText(e), tone: 'error' });
    }
  };

  const clear = () => {
    if (!confirmClear) { setConfirmClear(true); setTimeout(() => setConfirmClear(false), 5000); return; }
    setConfirmClear(false);
    void emptyCart();
  };

  return (
    <div className="page shop">
      <header className="dash-top hrow">
        <div className="greet"><h1>Courses</h1><p>{todo.length === 0 ? 'Rien à acheter' : plural(todo.length, 'article à acheter', 'articles à acheter')}</p></div>
        {list.input.audio && (
          <div className="dash-tools">
            <button type="button" className="mic" onClick={() => void talk()} disabled={!canTalk} aria-label="Dicter la liste" title={micWhy || 'Dicter la liste'}><Icon name="mic" /></button>
          </div>
        )}
      </header>

      <form className="quick shop-add" onSubmit={(e) => { e.preventDefault(); void add(); }}>
        <input ref={input} className="input" value={text} onChange={(e) => setText(e.target.value)} placeholder="Ajouter : lait, œufs, pain…" aria-label="Ajouter un ou plusieurs articles, séparés par des virgules"
          maxLength={500} enterKeyHint="done" autoComplete="off" autoCorrect="on" readOnly={busy} />
        {text.trim() && list.input.text && (
          <button type="button" className="mic -ghost" onClick={() => setQuick({ text: text.trim() })} aria-label="Comprendre la phrase" title="Comprendre la phrase (« il faut du lait, enlève le café »)"><Icon name="sparkles" /></button>
        )}
        <button type="submit" className="mic" disabled={!text.trim() || busy} aria-label="Ajouter"><Icon name="plus" /></button>
      </form>
      {micWhy && <span className="form-note">{micWhy}</span>}

      {list.items.length === 0 && (
        <div className="shop-empty"><Pict icon="cart" size="l" />La liste est vide<small>{list.input.audio ? 'Ajoute un article ci-dessus, ou dicte toute la liste avec le micro.' : 'Ajoute un article ci-dessus.'}</small></div>
      )}

      {todo.length === 0 && done.length > 0 && (
        <div className="shop-empty -s"><Pict icon="check" size="l" state="ok" />Tout est dans le panier</div>
      )}

      <div className="shop-cols">
        {groups.map((g) => (
          <section key={g.id || 'loose'} className="card -tight shop-aisle" aria-label={g.name}>
            <div className="shop-aisle-h"><h2>{g.name}</h2><small>{g.items.length}</small></div>
            {g.id === '' && <p className="shop-hint">{list.sorting === 'pending' ? 'Rangement automatique en cours…' : 'Touche un article pour choisir son rayon.'}</p>}
            <div className="list">{g.items.map((it) => <ItemRow key={it.id} item={it} onEdit={() => setEditing(it)} />)}</div>
          </section>
        ))}
      </div>

      {done.length > 0 && (
        <section className="card -tight shop-aisle shop-done" aria-label="Dans le panier">
          <div className="shop-aisle-h">
            <h2>Dans le panier</h2><small>{done.length}</small>
            <button type="button" className={cx('btn shop-clear', confirmClear && '-danger')} onClick={clear}>{confirmClear ? `Retirer ${done.length} ?` : 'Vider'}</button>
          </div>
          <div className="list">{done.map((it) => <ItemRow key={it.id} item={it} onEdit={() => setEditing(it)} />)}</div>
        </section>
      )}

      {editing && <ItemSheet list={list} item={list.items.find((it) => it.id === editing.id) ?? editing} onClose={() => setEditing(null)} />}
      {quick && <QuickSheet list={list} open={quick} onClose={() => setQuick(null)} onApplied={() => { if ('text' in quick) setText(''); }} />}
    </div>
  );
}

function ItemRow({ item, onEdit }: { item: ShopItem; onEdit: () => void }) {
  return (
    <div className={cx('row shop-row', item.done && 'is-done')}>
      <button type="button" role="checkbox" className="shop-check" aria-checked={item.done} aria-label={item.name} onClick={() => void toggle(item)}>
        <Icon name="check" />
      </button>
      <button type="button" className="shop-name" onClick={onEdit} aria-label={`Modifier ${item.name}`}>
        <span className="row-name">{item.name}</span>
        {item.qty && <span className="row-sub">{item.qty}</span>}
      </button>
    </div>
  );
}
