package main

// clampWindow: macOS has no per-connection window cap; the receive buffer alone bounds it there.
func clampWindow(fd int) {}

// markSocket: no gluetun there, so nothing to mark.
func markSocket(fd, mark int) error { return nil }
