package testsupport

import (
	"net"
	"net/http"
	"net/http/httptest"
	"time"
)

// readDelay is how late a server from NewDelayedServer hears the client, as over a real network.
const readDelay = 30 * time.Millisecond

// NewDelayedServer is httptest.NewServer with readDelay. The socket.io library attaches its listeners just after
// it starts a connection, so an answer without any delay can come first and the connection then hangs.
// What the server sends isn't delayed: spacing it out would hide messages handled out of order.
func NewDelayedServer(handler http.Handler) *httptest.Server {
	srv := httptest.NewUnstartedServer(handler)
	srv.Listener = delayedListener{srv.Listener}
	srv.Start()
	return srv
}

type delayedListener struct{ net.Listener }

func (l delayedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return delayedConn{c}, nil
}

type delayedConn struct{ net.Conn }

func (c delayedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		time.Sleep(readDelay)
	}
	return n, err
}
