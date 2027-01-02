//go:build aix || android || darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd || solaris

package internal

import (
	"syscall"
)

func executeMakeProxy(realMake, proxyName string, arguments, environment []string) error {
	return syscall.Exec(realMake, append([]string{proxyName}, arguments...), environment)
}
