// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import type { CI } from '../ci/model';
import type { CIType } from '../schema';
import { CIPreview } from './Preview';

const ID = '00000000-0000-4000-8000-000000000001';

describe('CIPreview', () => {
  it('offers Open, Edit, Impact and Changes, and lists no relationships', () => {
    const ci = { id: ID, type: 'application', name: 'haproxy', status: 'active', tags: [], drift: [],
      attributes: { processes: { observed: { value: ['haproxy'], source: 'agent', updated_at: '' } } } } as unknown as CI;
    const type = { name: 'application', display_name: 'Component', attribute_schema: { type: 'object', properties: { processes: { type: 'array', items: { type: 'string' } } } } } as unknown as CIType;
    render(<CIPreview ci={ci} type={type} />);
    const href = (name: string) => screen.getByRole('link', { name }).getAttribute('href');
    expect(href('Open')).toBe('#/cis/' + ID);
    expect(href('Edit')).toBe('#/cis/' + ID + '/edit');
    expect(href('Impact')).toBe('#/cis/' + ID + '?at=impact');
    expect(href('Changes')).toBe('#/cis/' + ID + '?at=changes');
    expect(screen.queryByText('Relationships')).toBeNull();
    expect(screen.getByText('haproxy', { selector: 'dd *, dd' })).toBeTruthy();
  });
});
