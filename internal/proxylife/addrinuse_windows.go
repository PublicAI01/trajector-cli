package proxylife

import (
	"errors"
	"syscall"
)

const wsaeaddrinuse = syscall.Errno(10048)

func addrInUse(err error) bool { return errors.Is(err, wsaeaddrinuse) }
