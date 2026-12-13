// SPDX-License-Identifier: AGPL-3.0-only

// The CI form's state, shared by the form and its "Runs on" picker.
import type { CI } from '../ci/model';
import { draftOf, read, type Draft, type Spec } from './fields';

// FormState is everything typed into the form. auto holds what the "Runs
// on" picks filled in last, so changing the picks updates those fields but
// leaves a typed value alone.
export interface FormState {
  name: string;
  status: string;
  owner: string;
  tags: string;
  drafts: Record<string, Draft>;
  auto: Record<string, unknown>;
  autoName: string;
}

// effectiveOf is a CI's value for key as config matching reads it:
// intended, else observed.
export function effectiveOf(c: CI, key: string): unknown {
  const st = (c.attributes || {})[key];
  const v = st && (st.intended || st.observed);
  return v ? v.value : undefined;
}

// fillEmpty sets a field only if it has no value yet.
export function fillEmpty(f: FormState, fields: Map<string, Spec>, k: string, v: unknown): FormState {
  const spec = fields.get(k);
  if (!spec || v === undefined) return f;
  let cur: unknown;
  try { cur = read(spec, f.drafts[k]); } catch { return f; }
  if (cur !== undefined) return f;
  return { ...f, drafts: { ...f.drafts, [k]: draftOf(spec, v) } };
}
