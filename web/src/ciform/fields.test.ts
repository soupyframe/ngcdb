// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from 'vitest';
import type { Schema } from '../schema';
import {
  check, deepEqual, draftOf, emptyDraft, itemWords, parseTags, problemsOf, read, specOf, splitProblems, typeSummary,
} from './fields';

const root: Schema = {
  type: 'object',
  properties: {},
  $defs: { env: { type: 'string', enum: ['prod', 'dev'] } },
};

const kind = (prop: Schema, value?: unknown) => specOf(root, 'k', prop, value).kind;

describe('specOf picks the widget from the schema', () => {
  it('by type and enum', () => {
    expect(kind({ type: 'string', enum: ['prod', 'dev'] })).toBe('enum');
    expect(kind({ const: 'x' })).toBe('enum');
    expect(kind({ type: 'boolean' })).toBe('bool');
    expect(kind({ type: 'integer' })).toBe('number');
    expect(kind({ type: ['number', 'null'] })).toBe('number');
    expect(kind({ type: 'string', format: 'ipv4' })).toBe('string');
    expect(kind({ type: 'array', items: { type: 'string' } })).toBe('list');
    expect(kind({ type: 'array', items: { enum: ['web', 'db'] } })).toBe('multi');
    expect(kind({ type: 'array', items: { type: 'object' } })).toBe('json');
  });

  it('keeps a typed scalar with anyOf a plain input, else JSON', () => {
    expect(kind({ type: 'string', anyOf: [{ format: 'ipv4' }, { format: 'ipv6' }] })).toBe('string');
    expect(kind({ anyOf: [{ type: 'string' }, { type: 'integer' }] })).toBe('json');
  });

  it('gives an object with listed simple properties a field each', () => {
    const p = { type: 'object', required: ['size_gb'], properties: { label: { type: 'string' }, size_gb: { type: 'integer' } } };
    const s = specOf(root, 'disk', p, undefined);
    expect(s.kind).toBe('object');
    // Required properties first, then by name.
    expect(s.children?.map((c) => [c.key, c.kind])).toEqual([['size_gb', 'number'], ['label', 'string']]);
    expect(kind({ type: 'object', additionalProperties: true, properties: { a: { type: 'string' } } })).toBe('json');
  });

  it('falls back to JSON for a stored value that does not fit the widget', () => {
    expect(kind({ type: 'array', items: { type: 'string' } }, 'one')).toBe('json');
    expect(kind({ type: 'object', properties: { a: { type: 'string' } } }, { a: 'x', b: 'y' })).toBe('json');
  });

  it('keeps an enum value the schema no longer allows', () => {
    const s = specOf(root, 'env', { enum: ['prod', 'dev'] }, 'test');
    expect(s.keep).toBe('test');
    expect(draftOf(s, 'test')).toBe('keep');
    expect(read(s, 'keep')).toBe('test');
  });

  it('follows $ref', () => {
    expect(kind({ type: 'array', items: { $ref: '#/$defs/env' } })).toBe('multi');
  });
});

describe('draftOf and read round-trip', () => {
  const cases: [Schema, unknown][] = [
    [{ enum: ['prod', 'dev'] }, 'dev'],
    [{ type: 'boolean' }, false],
    [{ type: 'integer' }, 42],
    [{ type: 'string' }, 'app01'],
    [{ type: 'array', items: { type: 'string' } }, ['a', 'b']],
    [{ type: 'array', items: { type: 'integer' } }, [80, 443]],
    [{ type: 'array', items: { enum: ['web', 'db'] } }, ['db']],
    [{ type: 'object', properties: { a: { type: 'string' }, n: { type: 'number' } } }, { a: 'x', n: 1.5 }],
    [{ type: 'array', items: { type: 'object' } }, [{ port: 22 }]],
  ];
  it.each(cases)('%j', (prop, value) => {
    const s = specOf(root, 'k', prop, value);
    expect(read(s, draftOf(s, value))).toEqual(value);
  });

  it('reads an empty field as no value', () => {
    for (const [prop] of cases) {
      const s = specOf(root, 'k', prop, undefined);
      expect(read(s, emptyDraft(s))).toBeUndefined();
    }
  });

  it('drops blank lines and spaces in a list', () => {
    const s = specOf(root, 'k', { type: 'array', items: { type: 'string' } }, undefined);
    expect(read(s, ' a \n\n b ')).toEqual(['a', 'b']);
  });

  it('says why a draft cannot be a value', () => {
    const int = specOf(root, 'k', { type: 'integer' }, undefined);
    expect(() => read(int, 'x')).toThrow('not a number');
    expect(() => read(int, '1.5')).toThrow('must be a whole number');
    const ports = specOf(root, 'k', { type: 'array', items: { type: 'integer' } }, undefined);
    expect(() => read(ports, '80\nhttp')).toThrow('line 2 ("http") is not a whole number');
    const json = specOf(root, 'k', { type: 'array', items: { type: 'object' } }, undefined);
    expect(() => read(json, '[{')).toThrow(/^not valid JSON/);
  });
});

describe('check', () => {
  it('checks type, enum and formats', () => {
    expect(check(root, { type: 'integer' }, 'x')).toEqual(['must be integer']);
    expect(check(root, { enum: ['prod', 'dev'], 'x-ngcdb-labels': { prod: 'Production' } }, 'test')).toEqual(['must be one of Production, dev']);
    expect(check(root, { type: 'string', format: 'ipv4' }, '192.0.2.300')).toEqual(['not a valid ipv4']);
    expect(check(root, { type: 'string', format: 'ipv4' }, '192.0.2.10')).toEqual([]);
    expect(check(root, { type: 'string', format: 'ipv6' }, '2001:db8::1')).toEqual([]);
    expect(check(root, { type: 'string', format: 'ipv6' }, '2001:db8::1::2')).toEqual(['not a valid ipv6']);
    expect(check(root, { type: 'string', format: 'hostname' }, 'app01.example.com')).toEqual([]);
  });

  it('checks limits and names list items by path', () => {
    expect(check(root, { type: 'integer', minimum: 1, maximum: 4094 }, 0)).toEqual(['at least 1']);
    expect(check(root, { type: 'string', pattern: '^hv-' }, 'app01')).toEqual(['does not match ^hv-']);
    const ports = { type: 'array', uniqueItems: true, items: { type: 'integer', maximum: 65535 } };
    expect(check(root, ports, [22, 70000, 22])).toEqual(['/2: repeats an earlier item', '/1: at most 65535']);
  });

  it('accepts a value matching one anyOf branch, and names the formats otherwise', () => {
    const ip = { type: 'string', anyOf: [{ format: 'ipv4' }, { format: 'ipv6' }] };
    expect(check(root, ip, '198.51.100.7')).toEqual([]);
    expect(check(root, ip, 'nope')).toEqual(['not a valid ipv4 or ipv6']);
  });

  it('checks objects: required, unknown and nested keys', () => {
    const p = { type: 'object', required: ['size_gb'], additionalProperties: false, properties: { size_gb: { type: 'integer' } } };
    expect(check(root, p, { label: 'x' })).toEqual(['size_gb: required', 'label: not allowed here']);
    expect(check(root, p, { size_gb: 'big' })).toEqual(['/size_gb: must be integer']);
  });
});

describe('problemsOf', () => {
  it('words list paths as items, and says nothing for an empty field', () => {
    const s = specOf(root, 'ips', { type: 'array', items: { type: 'string', format: 'ipv4' } }, undefined);
    expect(problemsOf(s, '192.0.2.1\nbad')).toEqual(['item 2: not a valid ipv4']);
    expect(problemsOf(s, '')).toEqual([]);
  });
});

describe('small helpers', () => {
  it('itemWords rewords paths', () => {
    expect(itemWords('/0: must be integer')).toBe('item 1: must be integer');
    expect(itemWords('/size_gb: must be integer')).toBe('size_gb: must be integer');
    expect(itemWords('must be integer')).toBe('must be integer');
  });

  it('splitProblems sorts server errors by the field they name', () => {
    const { general, byKey } = splitProblems(['memory_mb: must be integer', 'ips: /1: not a valid ipv4', 'name is taken'], new Set(['memory_mb', 'ips']));
    expect(general).toEqual(['name is taken']);
    expect(byKey.get('memory_mb')).toEqual(['must be integer']);
    expect(byKey.get('ips')).toEqual(['item 2: not a valid ipv4']);
  });

  it('typeSummary names a type in a few words', () => {
    expect(typeSummary(root, { type: 'array', items: { type: 'string', format: 'ipv4' } })).toBe('array of string (ipv4)');
    expect(typeSummary(root, { anyOf: [{ format: 'ipv4' }, { format: 'ipv6' }] })).toBe('string (ipv4 or ipv6)');
    expect(typeSummary(root, { enum: ['a'] })).toBe('enum');
  });

  it('deepEqual ignores key order', () => {
    expect(deepEqual({ a: 1, b: [1, { c: 2, d: 3 }] }, { b: [1, { d: 3, c: 2 }], a: 1 })).toBe(true);
    expect(deepEqual([1, 2], [2, 1])).toBe(false);
  });

  it('parseTags splits on commas and spaces, once each', () => {
    expect(parseTags(' web, db  web\nlb ')).toEqual(['web', 'db', 'lb']);
    expect(parseTags('')).toEqual([]);
  });
});
