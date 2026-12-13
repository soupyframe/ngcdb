// SPDX-License-Identifier: AGPL-3.0-only

// The impact answer (GET /api/impact), as the public contract in
// impact/wire.go and impact/schema/response.schema.json defines it.

export interface CI {
  id: string;
  type: string;
  name: string;
  status: string;
  owner?: string;
}

export interface Via {
  relationship: string;
  ci: string;
}

export interface Group {
  relationship: string;
  members: number;
  down: number;
}

export interface Affected {
  ci: CI;
  impact: 'full' | 'degraded';
  depth: number;
  via: Via;
  groups?: Group[];
  already_down?: boolean;
}

export interface Assumed {
  ci: CI;
  on?: CI; // down only as it runs on this CI
  source: string;
  ref?: string;
  reported_at: string;
}

export interface Named {
  id: string;
  type: string;
  name: string;
  impact: 'full' | 'degraded';
  already_down?: boolean;
}

export interface Summary {
  total: number;
  full: number;
  degraded: number;
  already_down: number;
  by_type: Record<string, number>;
  owners: string[];
  named: Named[];
}

export interface ImpactResponse {
  start: CI[];
  impacted: Affected[];
  summary: Summary;
  assumed: Assumed[];
}
