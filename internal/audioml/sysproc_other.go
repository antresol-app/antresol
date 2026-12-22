//go:build !linux

package audioml

import "syscall"

func sysProcAttr() *syscall.SysProcAttr { return nil }
