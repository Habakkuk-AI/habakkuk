package egress

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
)

// The docker relay carries the proxy's connections over the standard input
// and output of one `docker exec`, so it works with an engine in a virtual
// machine (Docker Desktop, OrbStack and the like), which cannot reach a
// socket or port on this machine, and with a container that has no network
// at all. Each frame is a type byte, a stream id and a length (4 bytes
// each, big-endian), then the payload.
const (
	frameReady byte = iota + 1 // relay to host: listening (once)
	frameOpen                  // relay to host: a new connection with this id
	frameData                  // either way: bytes for the stream
	frameClose                 // either way: no more bytes from this side
	frameReset                 // either way: drop the stream
)

const (
	maxFrame     = 32 << 10
	streamBuffer = 64 // frames queued per stream before the reader waits
)

// mux runs streams over one byte pipe.
type mux struct {
	wmu sync.Mutex
	w   *bufio.Writer

	mu      sync.Mutex
	streams map[uint32]*stream
	closed  bool
}

type stream struct {
	conn     net.Conn
	in       chan []byte // payloads for conn
	inClosed bool        // the far side is done; only the frame reader touches it
	once     sync.Once
	done     chan struct{} // closed when the stream is stopped
}

func newMux(w io.Writer) *mux {
	return &mux{w: bufio.NewWriterSize(w, maxFrame+9), streams: map[uint32]*stream{}}
}

func (m *mux) send(kind byte, id uint32, p []byte) error {
	var hdr [9]byte
	hdr[0] = kind
	binary.BigEndian.PutUint32(hdr[1:5], id)
	binary.BigEndian.PutUint32(hdr[5:9], uint32(len(p)))
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if _, err := m.w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := m.w.Write(p); err != nil {
		return err
	}
	return m.w.Flush()
}

func readFrame(r *bufio.Reader) (byte, uint32, []byte, error) {
	var hdr [9]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[5:9])
	if n > maxFrame {
		return 0, 0, nil, fmt.Errorf("relay frame of %d bytes is too large", n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, 0, nil, err
	}
	return hdr[0], binary.BigEndian.Uint32(hdr[1:5]), p, nil
}

// add registers conn as stream id, runs announce (which may be nil), and
// then pumps it: what conn reads goes out as data frames, and frames for
// id are written to conn. It returns false when the stream was not added.
func (m *mux) add(id uint32, conn net.Conn, announce func() error) bool {
	s := &stream{conn: conn, in: make(chan []byte, streamBuffer), done: make(chan struct{})}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = conn.Close()
		return false
	}
	m.streams[id] = s
	m.mu.Unlock()
	if announce != nil {
		if err := announce(); err != nil {
			m.remove(id)
			_ = conn.Close()
			return false
		}
	}
	in := s.in
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // far side to conn
		defer wg.Done()
		for {
			select {
			case p, ok := <-in:
				if !ok {
					closeWrite(conn)
					return
				}
				if _, err := conn.Write(p); err != nil {
					_ = m.send(frameReset, id, nil)
					s.stop()
					return
				}
			case <-s.done:
				return
			}
		}
	}()
	go func() { // conn to far side
		defer wg.Done()
		buf := make([]byte, maxFrame)
		for {
			n, err := conn.Read(buf)
			if n > 0 && m.send(frameData, id, buf[:n]) != nil {
				s.stop()
				return
			}
			if err != nil {
				_ = m.send(frameClose, id, nil)
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		_ = conn.Close()
		m.remove(id)
	}()
	return true
}

func (m *mux) remove(id uint32) {
	m.mu.Lock()
	delete(m.streams, id)
	m.mu.Unlock()
}

// stop ends the stream's connection at once.
func (s *stream) stop() {
	s.once.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

// deliver hands a frame to its stream. Only the frame reader calls it.
func (m *mux) deliver(kind byte, id uint32, p []byte) {
	m.mu.Lock()
	s := m.streams[id]
	m.mu.Unlock()
	if s == nil {
		return
	}
	switch kind {
	case frameData:
		if !s.inClosed {
			select {
			case s.in <- p:
			case <-s.done:
			}
		}
	case frameReset:
		s.stop()
		fallthrough
	case frameClose:
		if !s.inClosed {
			s.inClosed = true
			close(s.in)
		}
	}
}

// shutdown ends every stream.
func (m *mux) shutdown() {
	m.mu.Lock()
	m.closed = true
	list := make([]*stream, 0, len(m.streams))
	for _, s := range m.streams {
		list = append(list, s)
	}
	m.mu.Unlock()
	for _, s := range list {
		s.stop()
	}
}

// ServeRelay is the host side of the docker relay: it reads frames from r
// (the relay's output), opens a connection with dial for each new stream,
// and writes frames to w (the relay's input). It returns when r ends.
// ready, if set, is called once the relay is listening.
func ServeRelay(r io.Reader, w io.Writer, dial func() (net.Conn, error), ready func()) error {
	m := newMux(w)
	defer m.shutdown()
	br := bufio.NewReaderSize(r, maxFrame+9)
	for {
		kind, id, p, err := readFrame(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch kind {
		case frameReady:
			if ready != nil {
				ready()
			}
		case frameOpen:
			c, err := dial()
			if err != nil {
				_ = m.send(frameReset, id, nil)
				continue
			}
			m.add(id, c, nil)
		default:
			m.deliver(kind, id, p)
		}
	}
}

// relayStdio is the container side: it accepts connections on l, sends
// each as a new stream over w, and plays frames from r back to them. It
// returns when r ends (Habakkuk went away).
func relayStdio(l net.Listener, r io.Reader, w io.Writer) error {
	m := newMux(w)
	defer m.shutdown()
	if err := m.send(frameReady, 0, nil); err != nil {
		return err
	}
	go func() {
		var next uint32
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			next++
			id := next
			if !m.add(id, c, func() error { return m.send(frameOpen, id, nil) }) {
				return
			}
		}
	}()
	br := bufio.NewReaderSize(r, maxFrame+9)
	for {
		kind, id, p, err := readFrame(br)
		if err != nil {
			_ = l.Close()
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		m.deliver(kind, id, p)
	}
}
