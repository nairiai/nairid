//go:build windows

package utils

// Windows has no FIFOs inside ordinary folders, so opening a file there never waits for a writer.
const openWithoutBlocking = 0
