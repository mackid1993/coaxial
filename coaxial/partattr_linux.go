package main

import "syscall"

// partAttr: how the proxy or SOCKS part is started: it ends with the launcher (Linux).
func partAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} }
