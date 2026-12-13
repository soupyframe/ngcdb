// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import "errors"

// runAsService is for Windows; elsewhere systemd runs "ngcdb-agent run".
func runAsService() (bool, int) { return false, 0 }

func serviceCommand([]string, agentEnv, string) error {
	return errors.New("service install is for Windows; on Linux run the agent with systemd (see README.md)")
}

// restrictFile has nothing to do: the file is written with mode 0600.
func restrictFile(string) error { return nil }
