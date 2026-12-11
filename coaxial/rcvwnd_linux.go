package main

import "syscall"

// clampWindow caps the window a provider connection offers (see providerWindow).
func clampWindow(fd int) {
	syscall.SetsockoptInt(fd, syscall.IPPROTO_TCP, syscall.TCP_WINDOW_CLAMP, providerWindow)
}
