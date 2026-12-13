// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { CIFinder } from './CIFinder';

const ci = (n: number, type: string, name: string, env = '') => ({
  id: '00000000-0000-4000-8000-00000000000' + n, type, name, status: 'active', created_at: '', updated_at: '',
  attributes: env ? { environment: { intended: { value: env } } } : {},
});
const VMS = ci(1, 'service', 'Web Shop Production', 'production');
const REC = ci(2, 'application', 'shop-web', 'production');
const VM1 = ci(3, 'vm', 'web01', 'production');
const HV = ci(4, 'server', 'hv-01');
const WEB = ci(5, 'app_service_site', 'portal-web', 'test');

function hostWith(api: (path: string) => Promise<unknown>) {
  return {
    api: vi.fn(api),
    cis: async () => ({ cis: [VMS, REC, VM1, HV, WEB], truncated: false }),
  } as unknown as Host;
}
const types = [{ name: 'app_service_site', display_name: 'App Service app' }, { name: 'vm', display_name: 'Virtual machine' }];

describe('CIFinder', () => {
  it('filters by type and environment, and adds every match at once', async () => {
    const onAdd = vi.fn();
    render(<CIFinder host={hostWith(async () => types)} idPrefix="t" chosen={new Set([VM1.id])} onAdd={onAdd} />);
    fireEvent.change(await screen.findByLabelText('Environment'), { target: { value: 'production' } });
    expect(await screen.findByText(/2 CIs match/)).toBeTruthy(); // web01 is chosen already
    fireEvent.click(screen.getByRole('button', { name: 'Add all 2' }));
    expect(onAdd).toHaveBeenCalledWith([{ id: REC.id }, { id: VMS.id }]);
    fireEvent.change(screen.getByLabelText('Environment'), { target: { value: '' } });
    fireEvent.change(screen.getByLabelText('Type'), { target: { value: 'app_service_site' } });
    expect(screen.getByRole('option', { name: 'App Service app (1)' })).toBeTruthy();
    fireEvent.click(await screen.findByRole('button', { name: 'portal-web' }));
    expect(onAdd).toHaveBeenLastCalledWith([{ id: WEB.id }]);
  });

  it('adds a component with the parts left ticked, each through the component', async () => {
    const onAdd = vi.fn();
    const host = hostWith(async (path) => {
      if (path === '/types') return types;
      if (path === '/cis/' + VMS.id + '/upstream?depth=4') {
        return { start: VMS, cis: [
          { ci: REC, depth: 1, via: { relationship: 'depends_on', ci: VMS.id } },
          { ci: VM1, depth: 2, via: { relationship: 'deployed_on', ci: REC.id } },
          { ci: HV, depth: 3, via: { relationship: 'runs_on', ci: VM1.id } },
        ] };
      }
      throw new Error('unexpected ' + path);
    });
    render(<CIFinder host={host} idPrefix="t" chosen={new Set()} onAdd={onAdd} />);
    fireEvent.change(await screen.findByLabelText('Add a CI'), { target: { value: 'shop' } });
    fireEvent.click(await screen.findByRole('button', { name: 'Add Web Shop Production with its parts' }));
    const hv = await screen.findByRole('checkbox', { name: /hv-01/ });
    fireEvent.click(hv);
    fireEvent.click(screen.getByRole('button', { name: 'Add Web Shop Production and 2 parts' }));
    expect(onAdd).toHaveBeenCalledWith([{ id: VMS.id }, { id: REC.id, via: VMS.id }, { id: VM1.id, via: VMS.id }]);
  });
});
