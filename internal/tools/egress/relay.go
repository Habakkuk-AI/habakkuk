package egress

import (
	"fmt"
	"net"
	"time"
)

// RelayPort is where commands find the proxy inside a network namespace or
// a docker sandbox: the relay listens on 127.0.0.1 there.
const RelayPort = 3128

// Relay accepts connections on l and joins each to a new connection to the
// proxy's unix socket, until l is closed. It is what lets a command with no
// network of its own reach the proxy: the socket is a file, which a network
// namespace does not cut off.
func Relay(l net.Listener, socket string) error {
	for {
		c, err := l.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return err
		}
		go func() {
			defer func() { _ = c.Close() }()
			up, err := net.DialTimeout("unix", socket, 10*time.Second)
			if err != nil {
				_, _ = fmt.Fprintf(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\n"+
					"habakkuk egress: the proxy cannot be reached (is Habakkuk running?): %v\n", err)
				return
			}
			defer func() { _ = up.Close() }()
			pipe(c, nil, up)
		}()
	}
}
