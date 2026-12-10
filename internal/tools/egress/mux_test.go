package egress

import (
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// The docker relay's two halves, joined by pipes as `docker exec -i`
// joins them: many connections at once, each echoed back intact.
func TestStdioRelayCarriesConnections(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); c.(*net.TCPConn).CloseWrite() }()
		}
	}()
	toHostR, toHostW := io.Pipe()
	toRelayR, toRelayW := io.Pipe()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relayDone := make(chan error, 1)
	go func() { relayDone <- relayStdio(l, toRelayR, toHostW) }()
	ready := make(chan struct{})
	var once sync.Once
	hostDone := make(chan error, 1)
	go func() {
		hostDone <- ServeRelay(toHostR, toRelayW, func() (net.Conn, error) { return net.Dial("tcp", echo.Addr().String()) },
			func() { once.Do(func() { close(ready) }) })
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay never said it was ready")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.Dial("tcp", l.Addr().String())
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			msg := make([]byte, 200<<10) // several frames
			rand.Read(msg)
			go func() { c.Write(msg); c.(*net.TCPConn).CloseWrite() }()
			got, err := io.ReadAll(c)
			if err != nil || !bytes.Equal(got, msg) {
				t.Errorf("echo: %d bytes, %v", len(got), err)
			}
		}()
	}
	wg.Wait()
	// Habakkuk going away (end of the relay's input) stops the relay.
	toRelayW.Close()
	select {
	case err := <-relayDone:
		if err != nil {
			t.Errorf("relay: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the relay did not stop when its input ended")
	}
	toHostW.Close()
	<-hostDone
}
