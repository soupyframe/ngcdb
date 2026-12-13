// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { Value, same } from './Value';

describe('Value', () => {
  it('shows missing, null and booleans in words', () => {
    expect(render(<Value v={undefined} />).container.textContent).toBe('—');
    expect(render(<Value v={null} />).container.textContent).toBe('none');
    expect(render(<Value v={true} />).container.textContent).toBe('yes');
    expect(render(<Value v={false} />).container.textContent).toBe('no');
    expect(render(<Value v={[]} />).container.textContent).toBe('none');
  });

  it('shows an enum value by its label, the stored value in the tooltip', () => {
    const p = { type: 'string', enum: ['prod', 'dev'], 'x-ngcdb-labels': { prod: 'Production' } };
    render(<Value v="prod" p={p} />);
    expect(screen.getByText('Production').getAttribute('title')).toBe('prod');
  });

  it('labels the items of a list of enum values', () => {
    const p = { type: 'array', items: { enum: ['web', 'db'], 'x-ngcdb-labels': { web: 'Web server', db: 'Database' } } };
    const { container } = render(<Value v={['web', 'db']} p={p} />);
    expect(container.textContent).toBe('Web server, Database');
  });

  it('sets addresses in monospace, linked to Resolve', () => {
    render(<Value v="192.0.2.10" p={{ type: 'string', format: 'ipv4' }} />);
    const a = screen.getByRole('link', { name: '192.0.2.10' });
    expect(a.getAttribute('href')).toContain('#/ipam/resolve?');
    expect(a.parentElement!.className).toBe('mono');
  });

  it('shows a date-time as a relative time with the exact one in the tooltip', () => {
    const iso = new Date(Date.now() - 3 * 3600 * 1000).toISOString();
    const { container } = render(<Value v={iso} p={{ type: 'string', format: 'date-time' }} />);
    const t = container.querySelector('time')!;
    expect(t.getAttribute('dateTime')).toBe(iso);
    expect(t.textContent).toMatch(/3 hours ago/);
    expect(t.getAttribute('title')).toContain(iso);
  });

  it('folds a list of more than 20 scalars behind "N items"', () => {
    const v = Array.from({ length: 21 }, (_, i) => 'pkg' + i);
    const { container } = render(<Value v={v} />);
    const fold = screen.getByRole('button', { name: '21 items' });
    expect(container.textContent).not.toContain('pkg0');
    fireEvent.click(fold);
    expect(container.textContent).toContain('pkg0, pkg1');
  });

  it('shows a short list of objects as a table, columns from x-ngcdb-columns', () => {
    const p = { type: 'array', items: { type: 'object', 'x-ngcdb-columns': ['display_name', 'process'] } };
    const v = [{ process: 'nginx', display_name: 'Web', state: 'running' }];
    const { container } = render(<Value v={v} p={p} />);
    expect([...container.querySelectorAll('th')].map((th) => th.textContent)).toEqual(['display name', 'process']);
    expect([...container.querySelectorAll('td')].map((td) => td.textContent)).toEqual(['Web', 'nginx']);
  });

  it('folds a list of more than 3 objects', () => {
    const v = [1, 2, 3, 4].map((n) => ({ port: n }));
    render(<Value v={v} />);
    expect(screen.getByRole('button', { name: '4 items' })).toBeTruthy();
  });

  it('shows a flat object as a key-value list', () => {
    const { container } = render(<Value v={{ cpu_count: 4, os_name: 'Linux' }} />);
    expect([...container.querySelectorAll('dt')].map((d) => d.textContent)).toEqual(['cpu count', 'os name']);
    expect([...container.querySelectorAll('dd')].map((d) => d.textContent)).toEqual(['4', 'Linux']);
  });

  it('falls back to JSON for a nested object', () => {
    const { container } = render(<Value v={{ disk: { size_gb: 40 } }} />);
    expect(container.querySelector('pre.json')?.textContent).toContain('"size_gb": 40');
  });
});

describe('same', () => {
  it('compares values as JSON', () => {
    expect(same([1, 'a'], [1, 'a'])).toBe(true);
    expect(same({ a: 1 }, { a: 2 })).toBe(false);
    expect(same(undefined, undefined)).toBe(true);
  });
});
