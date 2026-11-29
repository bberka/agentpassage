// Package testaddr hands tests addresses with no server behind them.
package testaddr

import (
	"fmt"
	"math/rand/v2"
	"net"
	"testing"
)

// Free is a local address nothing listens on. The port is below the range the
// system picks ":0" ports from, so a server another test starts meanwhile does
// not take it, as it can with a port that was listened on and closed.
func Free(t testing.TB) string {
	t.Helper()
	for range 100 {
		addr := fmt.Sprintf("127.0.0.1:%d", 20000+rand.IntN(10000))
		if l, err := net.Listen("tcp", addr); err == nil {
			l.Close()
			return addr
		}
	}
	t.Fatal("no free port between 20000 and 29999")
	return ""
}
