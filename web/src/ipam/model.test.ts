// SPDX-License-Identifier: AGPL-3.0-only
import { describe, expect, it } from 'vitest';
import { childBits, lastSeen, methodsText, percentText, type SeenAddress } from './model';

const s = (source: string, methods: string[], last: string): SeenAddress =>
  ({ id: source, address: '192.0.2.1', source, methods, first_seen: last, last_seen: last });

describe('network sweep sightings', () => {
  it('says how an address was seen, across sources', () => {
    expect(methodsText([s('agent', ['icmp', 'arp'], ''), s('ping', ['icmp', 'tcp:22'], '')])).toBe('ARP, ping, tcp:22');
  });
  it('takes the latest last seen', () => {
    expect(lastSeen([s('a', ['icmp'], '2026-11-28T10:00:00Z'), s('b', ['icmp'], '2026-11-29T09:00:00Z')])).toBe('2026-11-29T09:00:00Z');
  });
});

describe('childBits and percentText', () => {
  it('offers child lengths', () => {
    expect(childBits('10.0.0.0/16')).toEqual([17, 18, 19, 20, 21, 22, 23, 24]);
    expect(childBits('192.0.2.0/28')).toEqual([29, 30]);
    expect(childBits('192.0.2.0/30')).toEqual([]);
    expect(childBits('2001:db8::/60')).toEqual([61, 62, 63, 64]);
    expect(childBits('2001:db8::/64')).toEqual([65, 66, 67, 68, 69, 70, 71, 72]);
  });
  it('rounds shares', () => {
    expect(percentText(0)).toBe('0%');
    expect(percentText(0.01)).toBe('<0.1%');
    expect(percentText(5.25)).toBe('5.3%');
    expect(percentText(57.8)).toBe('58%');
  });
});
