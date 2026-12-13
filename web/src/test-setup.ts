// SPDX-License-Identifier: AGPL-3.0-only

// Vitest setup (vitest.config.ts): unmount what each test rendered. Not
// part of the bundle.
import { afterEach } from 'vitest';
import { cleanup } from '@testing-library/react';

afterEach(cleanup);
