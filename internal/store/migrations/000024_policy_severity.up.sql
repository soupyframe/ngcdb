-- SPDX-License-Identifier: AGPL-3.0-only

-- How much a failure of a policy matters: a server without
-- antivirus is critical, a wrong vCPU count low. Existing policies are
-- medium, the default.
ALTER TABLE policy ADD COLUMN severity text NOT NULL DEFAULT 'medium'
  CHECK (severity IN ('critical', 'high', 'medium', 'low'));
