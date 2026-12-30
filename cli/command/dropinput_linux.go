package command

import "golang.org/x/sys/unix"

// dropInput forgets what was typed into a terminal and not read yet.
func dropInput(terminal int) { _ = unix.IoctlSetInt(terminal, unix.TCFLSH, unix.TCIFLUSH) }
