package main

import "syscall"

// clampWindow caps the window a provider connection offers (see providerWindow).
func clampWindow(fd int) {
	syscall.SetsockoptInt(fd, syscall.IPPROTO_TCP, syscall.TCP_WINDOW_CLAMP, providerWindow)
}

// markSocket: the connection's packets carry mark (gluetun's own mark leaves outside the tunnel).
func markSocket(fd, mark int) error {
	return syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_MARK, mark)
}
