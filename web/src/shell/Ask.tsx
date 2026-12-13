// SPDX-License-Identifier: AGPL-3.0-only

// The in-page confirmation dialog behind Host.ask. window.confirm is not
// used: embedded browsers (and a tab where the person ticked "don't allow
// more dialogs") return false without showing it, which made confirmed
// actions silently do nothing. With no confirmLabel it is a notice with
// one OK button.
import { useEffect, useRef } from 'react';

export interface AskOpts {
  title: string;
  body: string;
  confirmLabel?: string;
  danger?: boolean;
}

export function AskDialog({ opts, onDone }: { opts: AskOpts; onDone(ok: boolean): void }) {
  const dlg = useRef<HTMLDialogElement>(null);
  const safe = useRef<HTMLButtonElement>(null);
  const answer = useRef(false);

  useEffect(() => {
    const d = dlg.current;
    if (!d) return;
    if (!d.open) d.showModal?.();
    safe.current?.focus(); // the safe choice has focus, so Enter doesn't destroy
  }, []);

  const done = (v: boolean) => {
    answer.current = v;
    if (dlg.current?.open) dlg.current.close();
    else onDone(v);
  };

  return (
    <dialog ref={dlg} className="ask" aria-labelledby="ask-title" aria-describedby="ask-body"
      onClose={() => onDone(answer.current)}
      onClick={(ev) => { if (ev.target === dlg.current) done(false); }}>
      <h2 id="ask-title">{opts.title}</h2>
      <div id="ask-body" className="ask-body">{opts.body}</div>
      <div className="form-actions">
        <button type="button" className={'btn ' + (opts.danger ? 'btn-danger-solid' : 'btn-primary')}
          ref={opts.confirmLabel ? undefined : safe} onClick={() => done(true)}>
          {opts.confirmLabel || 'OK'}
        </button>
        {opts.confirmLabel ? <button type="button" className="btn" ref={safe} onClick={() => done(false)}>Cancel</button> : null}
      </div>
    </dialog>
  );
}
