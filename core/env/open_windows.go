//go:build windows

package env

// Windows has no FIFOs inside ordinary folders, so opening a folder there never waits for a writer.
const openWithoutBlocking = 0
