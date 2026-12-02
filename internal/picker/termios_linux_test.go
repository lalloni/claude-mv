//go:build linux

package picker

import "golang.org/x/sys/unix"

const ioctlGetTermios = unix.TCGETS
