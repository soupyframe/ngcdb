// SPDX-License-Identifier: AGPL-3.0-only

// Variables shows a context's data: one row per top-level variable, an
// object as a nested key-value list, other values as an attribute value
// is rendered (guide §4: no raw JSON on a normal view); the JSON is behind
// a "Raw" toggle.
import { Value } from '../ui/Value';
import { varKeys } from './model';

const isObject = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v);

function Tree({ data }: { data: Record<string, unknown> }) {
  return (
    <dl className="kv">
      {Object.keys(data).sort().map((k) => [
        <dt key={k + ':k'}>{k}</dt>,
        <dd key={k + ':v'} className="value">
          {isObject(data[k]) && Object.keys(data[k] as object).length ? <Tree data={data[k] as Record<string, unknown>} /> : <Value v={data[k]} />}
        </dd>,
      ])}
    </dl>
  );
}

export function Variables({ data }: { data: Record<string, unknown> }) {
  if (!varKeys(data).length) return <p className="r-empty">No variables: the data is an empty object.</p>;
  return (
    <>
      <Tree data={data} />
      <details className="r-raw">
        <summary>Raw</summary>
        <pre className="json">{JSON.stringify(data, null, 2)}</pre>
      </details>
    </>
  );
}
