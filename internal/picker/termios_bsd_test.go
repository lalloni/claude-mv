//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package picker

import "golang.org/x/sys/unix"

const ioctlGetTermios = unix.TIOCGETA
