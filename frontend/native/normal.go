//go:build cgo && !interface_probe

package main

func newProbe() func(*screen) int { return func(*screen) int { return 0 } }
