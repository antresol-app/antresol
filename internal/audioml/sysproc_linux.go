package audioml

import "syscall"

// sysProcAttr has the kernel kill the helper if the server dies: a helper
// held with SIGSTOP would otherwise stay stopped, with its memory, for good.
func sysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} }
