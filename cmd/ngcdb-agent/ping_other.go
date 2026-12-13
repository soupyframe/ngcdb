// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux && !windows

package main

import (
	"context"
	"errors"
	"net/netip"
)

var errNoSweep = errors.New("the network sweep runs on Linux and Windows only")

func pingAll(context.Context, []netip.Addr) (map[netip.Addr]bool, error) { return nil, errNoSweep }

func readARP() ([]netip.Addr, error) { return nil, errNoSweep }
