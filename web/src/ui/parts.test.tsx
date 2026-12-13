// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { Card, Crumbs, Empty, ErrorBox, Facts, Head, NeedsAttention, StatusBadge, Tabs } from './parts';

describe('Crumbs', () => {
  it('links every step but the last, which is the current page', () => {
    render(<Crumbs trail={[['CIs', '#/cis'], ['VM', '#/cis?type=vm'], ['app01', null]]} />);
    expect(screen.getByRole('link', { name: 'CIs' }).getAttribute('href')).toBe('#/cis');
    expect(screen.getByRole('link', { name: 'VM' }).getAttribute('href')).toBe('#/cis?type=vm');
    expect(screen.queryByRole('link', { name: 'app01' })).toBeNull();
    expect(screen.getByText('app01').getAttribute('aria-current')).toBe('page');
  });
});

describe('Head', () => {
  it('shows the h1, the line under it and the actions', () => {
    render(<Head title="app01" sub="VM" primary={<a href="#/edit">Edit</a>} danger={<button type="button">Retire</button>} />);
    expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('app01');
    expect(screen.getByText('VM')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Edit' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Retire' })).toBeTruthy();
  });

  it('leaves out the line under the title when there is none', () => {
    const { container } = render(<Head title="app01" />);
    expect(container.querySelector('.r-sub')).toBeNull();
  });
});

describe('Facts', () => {
  it('renders nothing when there are no facts', () => {
    const { container } = render(<Facts facts={[]} />);
    expect(container.innerHTML).toBe('');
  });

  it('renders a term and a value per fact, in order', () => {
    const { container } = render(<Facts facts={[{ label: 'Environment', value: 'prod' }, { label: 'Runs on', value: 'hv-01' }]} />);
    expect([...container.querySelectorAll('dt')].map((d) => d.textContent)).toEqual(['Environment', 'Runs on']);
    expect([...container.querySelectorAll('dd')].map((d) => d.textContent)).toEqual(['prod', 'hv-01']);
  });
});

describe('NeedsAttention', () => {
  it('renders nothing when all is well', () => {
    const { container } = render(<NeedsAttention items={[]} />);
    expect(container.innerHTML).toBe('');
  });

  it('lists each item with its kind as a class', () => {
    render(<NeedsAttention items={[
      { kind: 'drift', title: 'Drift', body: '2 values differ' },
      { kind: 'stale', title: 'Stale', body: 'collectors stopped reporting it' },
    ]} />);
    const region = screen.getByRole('region', { name: 'Needs attention' });
    const items = region.querySelectorAll('li');
    expect(items).toHaveLength(2);
    expect(items[0].className).toBe('r-att-drift');
    expect(items[0].textContent).toBe('Drift 2 values differ');
  });
});

describe('Tabs', () => {
  const tabs = [{ id: 'overview', label: 'Overview' }, { id: 'changes', label: 'Changes', count: 3 }, { id: 'more', label: 'More', count: 0 }];

  it('marks the open tab and shows non-zero counts', () => {
    render(<Tabs label="CI sections" tabs={tabs} value="changes" onChange={() => {}} />);
    expect(screen.getByRole('tablist', { name: 'CI sections' })).toBeTruthy();
    const changes = screen.getByRole('tab', { name: /^Changes/ });
    expect(changes.textContent).toBe('Changes (3)');
    expect(changes.getAttribute('aria-selected')).toBe('true');
    expect(changes.getAttribute('aria-controls')).toBe('panel-changes');
    expect(screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected')).toBe('false');
    // A zero count is left out, not shown as 0.
    expect(screen.getByRole('tab', { name: 'More' }).textContent).toBe('More');
  });

  it('calls onChange with the tab picked', () => {
    const onChange = vi.fn();
    render(<Tabs label="CI sections" tabs={tabs} value="overview" onChange={onChange} />);
    fireEvent.click(screen.getByRole('tab', { name: 'More' }));
    expect(onChange).toHaveBeenCalledWith('more');
  });
});

describe('Card', () => {
  it('shows a title with its count and the actions', () => {
    render(<Card title="Packages" count={12} actions={<button type="button">Add</button>}><p>body</p></Card>);
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('Packages (12)');
    expect(screen.getByRole('button', { name: 'Add' })).toBeTruthy();
    expect(screen.getByText('body')).toBeTruthy();
  });

  it('has no head without a title, and no count of zero', () => {
    const { container, rerender } = render(<Card><p>body</p></Card>);
    expect(container.querySelector('.r-card-head')).toBeNull();
    rerender(<Card title="Packages" count={0}><p>body</p></Card>);
    expect(container.querySelector('.r-count')).toBeNull();
  });
});

describe('StatusBadge, Empty, ErrorBox', () => {
  it('names the status in text and class', () => {
    render(<StatusBadge status="stale" />);
    expect(screen.getByText('stale').className).toBe('r-status r-status-stale');
  });

  it('shows an empty state', () => {
    render(<Empty>No packages reported.</Empty>);
    expect(screen.getByText('No packages reported.').className).toBe('r-empty');
  });

  it('shows an API error with its details as an alert', () => {
    render(<ErrorBox error={{ message: 'schema validation failed', details: ['memory_mb: must be integer'] }} />);
    const alert = screen.getByRole('alert');
    expect(alert.textContent).toContain('schema validation failed');
    expect(screen.getByRole('listitem').textContent).toBe('memory_mb: must be integer');
  });

  it('shows a plain error as text', () => {
    render(<ErrorBox error={new Error('network down')} />);
    expect(screen.getByRole('alert').textContent).toBe('network down');
  });
});
