package main

import "syscall"

// partAttr: how the proxy or SOCKS part is started. macOS has no parent-death signal: the part watches its
// parent itself and ends when the launcher is gone (watchParent in native_darwin.go).
func partAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }
