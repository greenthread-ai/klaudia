//go:build !unix

package tui

func hungUp(uintptr) bool { return false }
