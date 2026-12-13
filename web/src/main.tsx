// SPDX-License-Identifier: AGPL-3.0-only

// Entry point of the bundle (ui/react/ngcdb-react.js), which index.html
// loads with defer: it draws the whole UI, shell and pages, into #root.
import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './shell/App';

const root = document.getElementById('root');
if (root) {
  createRoot(root).render(<StrictMode><App /></StrictMode>);
}
