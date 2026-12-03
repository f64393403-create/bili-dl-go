//go:build !windows

package ui

func enableWindowsVT() bool {
	return false
}
