// SPDX-License-Identifier: AGPL-3.0-only

// Stroke icons for the rail, drawn in currentColor. Placeholders until the
// icons are drawn properly.
import type { ReactNode } from 'react';

function Svg({ children, size = 20 }: { children: ReactNode; size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2"
      strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      {children}
    </svg>
  );
}

export const icons = {
  cis: <Svg><rect x="3" y="4" width="18" height="6" rx="1" /><rect x="3" y="14" width="18" height="6" rx="1" /></Svg>,
  impact: <Svg><circle cx="6" cy="12" r="2.5" /><circle cx="18" cy="6" r="2.5" /><circle cx="18" cy="18" r="2.5" /><path d="M8.3 11l7.4-3.8M8.3 13l7.4 3.8" /></Svg>,
  ipam: <Svg><path d="M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z" /></Svg>,
  changes: <Svg><rect x="4" y="5" width="16" height="16" rx="2" /><path d="M4 10h16M9 3v4M15 3v4M9 15l2 2 4-4" /></Svg>,
  known: <Svg><path d="M12 3l9 16H3z" /><path d="M12 10v4M12 17h0" /></Svg>,
  compliance: <Svg><path d="M12 3l8 3v6c0 4.5-3.4 8-8 9-4.6-1-8-4.5-8-9V6z" /><path d="M8.5 12l2.5 2.5 4.5-5" /></Svg>,
  ingest: <Svg><path d="M12 3v12M7 10l5 5 5-5M4 21h16" /></Svg>,
  model: <Svg><path d="M4 6h10M18 6h2M4 12h4M12 12h8M4 18h12M20 18h0" /><circle cx="16" cy="6" r="2" /><circle cx="10" cy="12" r="2" /><circle cx="18" cy="18" r="2" /></Svg>,
  audit: <Svg><path d="M4 12a8 8 0 1 1 2.6 5.9M4 20v-4h4" /><path d="M12 8v4l3 2" /></Svg>,
  tokens: <Svg><circle cx="8" cy="16" r="4" /><path d="M11 13l8-8M16 8l3 3M13.5 10.5l2 2" /></Svg>,
  people: <Svg><circle cx="9" cy="8" r="3.5" /><path d="M2.5 20c0-3.5 2.9-5.5 6.5-5.5s6.5 2 6.5 5.5M16 4.8a3.5 3.5 0 0 1 0 6.4M18 15c2.2.7 3.5 2.4 3.5 5" /></Svg>,
  search: <Svg size={16}><circle cx="11" cy="11" r="7" /><path d="M20 20l-3.5-3.5" /></Svg>,
  moon: <Svg size={18}><path d="M12 3a9 9 0 1 0 9 9 7 7 0 0 1-9-9z" /></Svg>,
  sun: <Svg size={18}><circle cx="12" cy="12" r="4" /><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4" /></Svg>,
  account: <Svg size={18}><circle cx="12" cy="8" r="4" /><path d="M4 21c0-4 3.6-6.5 8-6.5s8 2.5 8 6.5" /></Svg>,
  chevron: <Svg size={14}><path d="M9 6l6 6-6 6" /></Svg>,
  signOut: <Svg size={18}><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9" /></Svg>,
};
