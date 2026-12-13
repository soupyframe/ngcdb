// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// smbiosSystem is the System Information structure (SMBIOS type 1): what
// Linux exposes under /sys/class/dmi/id as sys_vendor, product_name,
// product_serial and product_uuid.
type smbiosSystem struct {
	Vendor, Product, Serial, UUID string
}

// parseRawSMBIOS reads the buffer Windows' GetSystemFirmwareTable('RSMB')
// returns (a RawSMBIOSData header, then the structure table) and returns
// the first type 1 structure. The UUID is formatted as Linux and dmidecode
// do: from SMBIOS 2.6 on, its first three fields are little-endian.
func parseRawSMBIOS(buf []byte) (smbiosSystem, error) {
	if len(buf) < 8 {
		return smbiosSystem{}, errors.New("SMBIOS data too short")
	}
	major, minor := buf[1], buf[2]
	n := int(binary.LittleEndian.Uint32(buf[4:8]))
	table := buf[8:]
	if n < len(table) {
		table = table[:n]
	}
	for len(table) >= 4 {
		typ, length := table[0], int(table[1])
		if length < 4 || length > len(table) {
			break
		}
		formatted := table[:length]
		// The strings follow the formatted area and end with two NULs.
		rest := table[length:]
		end := 0
		for end+1 < len(rest) && (rest[end] != 0 || rest[end+1] != 0) {
			end++
		}
		strs := splitSMBIOSStrings(rest[:end])
		next := end + 2
		if typ == 1 {
			s := smbiosSystem{
				Vendor:  smbiosString(formatted, 4, strs),
				Product: smbiosString(formatted, 5, strs),
				Serial:  smbiosString(formatted, 7, strs),
			}
			if length >= 0x19 {
				s.UUID = formatSMBIOSUUID(formatted[8:24], major > 2 || (major == 2 && minor >= 6))
			}
			return s, nil
		}
		if typ == 127 || next > len(rest) {
			break
		}
		table = rest[next:]
	}
	return smbiosSystem{}, errors.New("no SMBIOS system information (type 1)")
}

func splitSMBIOSStrings(b []byte) []string {
	var out []string
	start := 0
	for i, c := range b {
		if c == 0 {
			out = append(out, string(b[start:i]))
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, string(b[start:]))
	}
	return out
}

// smbiosString resolves the 1-based string number at formatted[off].
func smbiosString(formatted []byte, off int, strs []string) string {
	if off >= len(formatted) {
		return ""
	}
	i := int(formatted[off])
	if i == 0 || i > len(strs) {
		return ""
	}
	return strs[i-1]
}

// formatSMBIOSUUID formats the 16 UUID bytes; all zeros (not set) or all
// 0xFF (not present) give "".
func formatSMBIOSUUID(b []byte, littleEndianFields bool) string {
	zero, ff := true, true
	for _, c := range b {
		zero = zero && c == 0
		ff = ff && c == 0xff
	}
	if zero || ff {
		return ""
	}
	u := make([]byte, 16)
	copy(u, b)
	if littleEndianFields {
		u[0], u[1], u[2], u[3] = u[3], u[2], u[1], u[0]
		u[4], u[5] = u[5], u[4]
		u[6], u[7] = u[7], u[6]
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}
