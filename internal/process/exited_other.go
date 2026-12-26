//go:build !linux && !windows

package process

// exited is false: signal 0 is the whole check where there is no /proc, and launchd reaps orphans on macOS.
func exited(int) bool {
	return false
}
