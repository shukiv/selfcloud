// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// Version is the desktop app's package version. The package scripts set it with
// -ldflags "-X github.com/shukiv/selfcloud/desktop/internal/app.Version=X.Y.Z". A build that was not packaged this way
// says "dev" and does not check for updates.
var Version = "dev"
