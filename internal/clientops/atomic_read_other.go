//go:build !windows

package clientops

func isTransientWindowsReadError(error) bool {
	return false
}
