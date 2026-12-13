// SPDX-License-Identifier: AGPL-3.0-only

// Package pkgver compares package version strings the way rpm and dpkg
// broadly do, so "hosts running openssl < 3.0.15" works for both families
// without knowing which a host uses.
//
// A version is an optional numeric epoch ("2:"), then segments: runs of
// digits compare as numbers, runs of letters as strings, and a digit run is
// newer than a letter run. Other characters (".", "-", "+", "_") only
// separate segments. "~" sorts before anything, even the end of the string
// (1.0~rc1 < 1.0). When one version runs out of segments first, it is the
// older one. This is rpm's rpmvercmp with the epoch handled first; dpkg
// differs only in rare cases (how letters compare with "+" and "."), which
// don't occur in ordinary version strings.
package pkgver

import "strings"

// Compare returns -1 if a is older than b, 0 if they are equal, +1 if a is
// newer.
func Compare(a, b string) int {
	ea, ra := splitEpoch(a)
	eb, rb := splitEpoch(b)
	if c := compareNumeric(ea, eb); c != 0 {
		return c
	}
	return compareSegments(ra, rb)
}

// splitEpoch returns the epoch digits ("0" if none) and the rest.
func splitEpoch(v string) (string, string) {
	if i := strings.IndexByte(v, ':'); i > 0 && allDigits(v[:i]) {
		return v[:i], v[i+1:]
	}
	return "0", v
}

func compareSegments(a, b string) int {
	for len(a) > 0 || len(b) > 0 {
		a = strings.TrimLeftFunc(a, isSeparator)
		b = strings.TrimLeftFunc(b, isSeparator)
		ta, tb := strings.HasPrefix(a, "~"), strings.HasPrefix(b, "~")
		if ta || tb {
			switch {
			case ta && !tb:
				return -1
			case tb && !ta:
				return 1
			}
			a, b = a[1:], b[1:]
			continue
		}
		if a == "" || b == "" {
			break
		}
		var sa, sb string
		if isDigit(a[0]) {
			sa, a = span(a, isDigit)
			sb, b = span(b, isDigit)
			if sb == "" {
				return 1 // a number is newer than letters
			}
			if c := compareNumeric(sa, sb); c != 0 {
				return c
			}
			continue
		}
		sa, a = span(a, isAlpha)
		sb, b = span(b, isAlpha)
		if sb == "" {
			return -1
		}
		if c := strings.Compare(sa, sb); c != 0 {
			return c
		}
	}
	switch {
	case a == "" && b == "":
		return 0
	case a == "":
		return -1
	default:
		return 1
	}
}

// compareNumeric compares two digit strings of any length as numbers.
func compareNumeric(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func span(s string, f func(byte) bool) (string, string) {
	i := 0
	for i < len(s) && f(s[i]) {
		i++
	}
	return s[:i], s[i:]
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isSeparator(r rune) bool {
	return r != '~' && !(r < 128 && (isDigit(byte(r)) || isAlpha(byte(r))))
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return s != ""
}
