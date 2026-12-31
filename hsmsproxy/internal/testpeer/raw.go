package testpeer

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The STypes that the tests use.
const (
	Data        = 0
	SelectReq   = 1
	SelectRsp   = 2
	DeselectReq = 3
	LinktestReq = 5
	LinktestRsp = 6
	RejectReq   = 7
	SeparateReq = 9
)

// Frame is an HSMS message without its length field: the header and the body.
type Frame []byte

// Raw is a socket on which a test reads and writes frames of its own.
type Raw struct {
	net.Conn
	mu sync.Mutex
}

// NewFrame returns a control frame with the given SType and System Bytes.
func NewFrame(sType byte, id uint32) Frame {
	return binary.BigEndian.AppendUint32([]byte{0xff, 0xff, 0, 0, 0, sType}, id)
}

// NewData returns a data frame; stream has its top bit set if a reply is expected.
func NewData(session uint16, stream, function byte, id uint32, body ...byte) Frame {
	header := binary.BigEndian.AppendUint16(nil, session)
	header = append(header, stream, function, 0, Data)

	return append(binary.BigEndian.AppendUint32(header, id), body...)
}

// SType returns the kind of the frame.
func (f Frame) SType() byte { return f[5] }

// ID returns the System Bytes.
func (f Frame) ID() uint32 { return binary.BigEndian.Uint32(f[6:10]) }

// Is reports whether the frame is a data message with the given stream and function.
func (f Frame) Is(stream, function byte) bool {
	return f.SType() == Data && f[2]&0x7f == stream && f[3] == function
}

// Asks reports whether the frame is a data message that asks for a reply.
func (f Frame) Asks() bool { return f.SType() == Data && f[2]&0x80 != 0 }

// Reply returns the frame that answers a data message with the given body.
func (f Frame) Reply(body ...byte) Frame {
	reply := append(bytes.Clone(f[:10]), body...)
	reply[2] &= 0x7f
	reply[3]++

	return reply
}

// Response returns the frame that accepts a Select.req or answers a Linktest.req.
func (f Frame) Response() Frame {
	r := bytes.Clone(f[:10])
	r[2], r[3] = 0, 0
	r[5]++

	return r
}

// Send writes frames in one write.
func (r *Raw) Send(frames ...Frame) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	var b []byte
	for _, f := range frames {
		b = append(binary.BigEndian.AppendUint32(b, uint32(len(f))), f...) //nolint:gosec // frames of a test are short
	}

	_, err := r.Write(b)

	return err
}

// Receive reads one frame.
func (r *Raw) Receive() (Frame, error) {
	var length [4]byte
	if _, err := io.ReadFull(r, length[:]); err != nil {
		return nil, err
	}

	f := make(Frame, binary.BigEndian.Uint32(length[:]))
	_, err := io.ReadFull(r, f)

	return f, err
}

// Closed waits until the other side has closed the socket, and returns the frames that came before.
func (r *Raw) Closed(t testing.TB) []Frame {
	t.Helper()
	require.NoError(t, r.SetReadDeadline(time.Now().Add(Timeout)))

	var frames []Frame

	for {
		f, err := r.Receive()
		if err != nil {
			var timeout net.Error
			require.False(t, asTimeout(err, &timeout), "the socket is still open")

			return frames
		}

		frames = append(frames, f)
	}
}

// Next reads frames until one has the given SType, and returns it.
// It answers a Linktest.req on the way.
func (r *Raw) Next(t testing.TB, sType byte) Frame {
	t.Helper()
	require.NoError(t, r.SetReadDeadline(time.Now().Add(Timeout)))

	for {
		f, err := r.Receive()
		require.NoError(t, err)

		if f.SType() == sType {
			return f
		}

		if f.SType() == LinktestReq {
			require.NoError(t, r.Send(f.Response()))
		}
	}
}

// RawEquipment listens on a free port and calls on for every frame of every connection.
// It answers a Select.req or a Linktest.req itself, unless on returns true.
func RawEquipment(t testing.TB, on func(r *Raw, f Frame) bool) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var (
		conns     []net.Conn
		wg        sync.WaitGroup
		accepting = make(chan struct{})
	)

	serve := func(conn net.Conn) {
		defer func() { _ = conn.Close() }()

		r := &Raw{Conn: conn}

		for {
			f, err := r.Receive()
			if err != nil {
				return
			}

			if !on(r, f) && (f.SType() == SelectReq || f.SType() == LinktestReq) {
				_ = r.Send(f.Response())
			}
		}
	}

	go func() {
		defer close(accepting)

		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			conns = append(conns, conn)
			wg.Go(func() { serve(conn) })
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-accepting // a connection that comes just now is closed too

		for _, conn := range conns {
			_ = conn.Close()
		}
		wg.Wait()
	})

	return ln.Addr().String()
}

// Request connects to the proxy and writes request.
func Request(t testing.TB, proxy, request string) *Raw {
	t.Helper()

	conn, err := net.Dial("tcp", proxy)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	_, err = io.WriteString(conn, request)
	require.NoError(t, err)

	return &Raw{Conn: conn}
}

// Connect sends a CONNECT for target with the given header lines, and does not wait for the answer.
func Connect(t testing.TB, proxy, target string, header ...string) *Raw {
	t.Helper()

	lines := append([]string{"CONNECT " + target + " HTTP/1.1", "Host: " + target}, header...)

	return Request(t, proxy, strings.Join(lines, "\r\n")+"\r\n\r\n")
}

// Answer reads the answer to a CONNECT, and nothing behind a 200.
// It returns the status and the body, or 0 if the socket was closed without an answer.
func (r *Raw) Answer(t testing.TB) (int, string) {
	t.Helper()

	status, reason, err := r.ReadAnswer()

	var timeout net.Error
	require.False(t, errors.As(err, &timeout) && timeout.Timeout(), "no answer")

	return status, reason
}

// ReadAnswer is Answer for a goroutine that must not end the test.
func (r *Raw) ReadAnswer() (int, string, error) {
	if err := r.SetReadDeadline(time.Now().Add(Timeout)); err != nil {
		return 0, "", err
	}

	var head []byte
	for !bytes.HasSuffix(head, []byte("\r\n\r\n")) {
		var b [1]byte
		if _, err := r.Read(b[:]); err != nil {
			return 0, "", err
		}

		head = append(head, b[0])
	}

	if bytes.HasPrefix(head, []byte("HTTP/1.1 200 ")) {
		return http.StatusOK, "", nil
	}

	resp, err := http.ReadResponse(bufio.NewReader(io.MultiReader(bytes.NewReader(head), r)), nil)
	if err != nil {
		return 0, "", err
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", err
	}

	// The proxy closes the socket behind a refusal.
	if _, err = io.Copy(io.Discard, r); err != nil {
		return 0, "", err
	}

	return resp.StatusCode, string(body), nil
}

// Select sends a Select.req and waits for its response, which has to be the first frame.
func (r *Raw) Select(t testing.TB) {
	t.Helper()
	require.NoError(t, r.Send(NewFrame(SelectReq, 1)))
	require.NoError(t, r.SetReadDeadline(time.Now().Add(Timeout)))

	f, err := r.Receive()
	require.NoError(t, err)
	require.Equal(t, NewFrame(SelectRsp, 1), f)
}

func asTimeout(err error, target *net.Error) bool {
	return errors.As(err, target) && (*target).Timeout()
}
