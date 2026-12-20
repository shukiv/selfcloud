// SPDX-License-Identifier: AGPL-3.0-or-later

// Package version holds the build version.
package version

import "regexp"

// Version is set at link time:
//
//	go build -ldflags "-X selfcloud/internal/version.Version=1.2.3"
var Version = "dev"

// Release is the number of the signed client release this program is, set at link time like Version (-X sets only
// strings). Empty, or anything but a number from 1 to 999999, means this program is not a numbered release.
var Release = ""

var releaseNumber = regexp.MustCompile(`^[1-9][0-9]{0,5}$`)

// String is the build version, for a command that prints it.
func String() string { return Version }

// ReleaseNumber is Release as a number, or 0 when this program is not a numbered release.
func ReleaseNumber() int { return parseRelease(Release) }

func parseRelease(s string) int {
	if !releaseNumber.MatchString(s) {
		return 0
	}
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}
