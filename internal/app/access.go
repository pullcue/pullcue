package app

import (
	"net"

	"github.com/pullcue/pullcue/internal/status"
)

// access is who can read the status page, for the page itself.
func (a *App) access() status.Access {
	return status.Access{
		LocalAddr:   a.Config.StatusListenAddr,
		Loopback:    isLoopback(a.statusAddr),
		BehindProxy: a.Config.StatusBehindProxy,
	}
}

// isLoopback reports whether only the same machine or pod can reach addr.
func isLoopback(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.IP.IsLoopback()
}
