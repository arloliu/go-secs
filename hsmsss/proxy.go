package hsmsss

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// maxProxyAnswer bounds what is read of a proxy's answer: status line, headers and reason together.
const maxProxyAnswer = 8 << 10

// ProxySettings are the settings a client sends to an HSMS proxy with [WithProxy].
//
// They apply to the proxy's own link to the equipment, and to what the proxy does while no client is connected.
// A nil field is not sent, so the proxy's configuration decides.
type ProxySettings struct {
	// T6 is the control transaction timeout on the proxy's link to the equipment.
	// It must be > 0.
	T6 *time.Duration
	// T8 is the network intercharacter timeout on the proxy's link to the equipment.
	// It must be > 0.
	T8 *time.Duration
	// LinktestInterval is the interval of the proxy's own linktests to the equipment.
	// 0 turns them off.
	LinktestInterval *time.Duration
	// LinktestFailThreshold is the number of consecutive failed linktests after which the proxy drops the equipment's link.
	// It must be >= 1.
	LinktestFailThreshold *int
	// MaxClientAway is how long the proxy keeps the equipment's link up without a client.
	// It must be > 0.
	MaxClientAway *time.Duration
	// ResendUnanswered makes the proxy send the messages that a client received and did not answer to the next client.
	ResendUnanswered *bool
}

// WithProxy connects to the equipment through the HSMS proxy at addr, given as "host:port".
//
// Such a proxy keeps the link to the equipment up while the client restarts.
// The host and port of [NewConfig] remain those of the equipment.
// Every dial, a reconnect included, connects to the proxy instead,
// names the equipment and the given settings in an HTTP CONNECT request,
// and starts HSMS on the same socket after the proxy has answered 200.
//
// Any other answer is a failed dial, and its error contains the proxy's status and reason.
// It is treated like any failed dial:
// a reconnect tries again, and so does a first Open with [github.com/arloliu/go-secs/v2/hsms.OpenBackground],
// while one with [github.com/arloliu/go-secs/v2/hsms.OpenWaitSelected] returns the error.
// An attempt in the background only logs its error, at debug level.
//
// The proxy answers only once the equipment has accepted its Select, and the dial, so also the first Open, waits for that.
// Set [WithConnectTimeout], which bounds this wait too; without it a proxy that does not answer blocks the dial.
// With OpenWaitSelected the timeout should be longer than the proxy's own limits for reaching the equipment.
// With OpenBackground a shorter one also works, because a later attempt finds the equipment connected.
//
// The connection's own timers and linktest options apply to the socket between client and proxy, and are not sent;
// settings holds the values for the proxy's side.
// The addresses that [github.com/arloliu/go-secs/v2/hsms.WithSocketObserver] reports are those of the socket to the proxy.
//
// The proxy is dialed with the function of [WithDialer], if one is set.
// This option is for the active role only: together with [WithPassive] it is a configuration error.
func WithProxy(addr string, settings ProxySettings) Option {
	return func(c *Config) error {
		if _, port, err := net.SplitHostPort(addr); err != nil || port == "" {
			return fmt.Errorf("WithProxy: address %q is not host:port", addr)
		}

		header, err := settings.header()
		if err != nil {
			return fmt.Errorf("WithProxy: %w", err)
		}

		c.proxyAddr = addr
		c.proxyHeader = header

		return nil
	}
}

// proxyConnect asks the proxy behind conn for a link to target and returns nil once the proxy has answered 200.
//
// It parses the answer itself, because net/http would be linked into every program that uses this package.
func proxyConnect(conn io.ReadWriter, target, header string) error {
	request := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n" + header + "\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		return fmt.Errorf("send the CONNECT: %w", err)
	}

	limited := &io.LimitedReader{R: conn, N: maxProxyAnswer}
	buffered := bufio.NewReader(limited)
	answer := textproto.NewReader(buffered)

	readError := func(err error) error {
		if limited.N <= 0 {
			return fmt.Errorf("the answer is longer than %d bytes", maxProxyAnswer)
		}

		return fmt.Errorf("read the answer: %w", err)
	}

	line, err := answer.ReadLine()
	if err != nil {
		return readError(err)
	}

	proto, status, _ := strings.Cut(line, " ")
	if proto != "HTTP/1.1" && proto != "HTTP/1.0" {
		return fmt.Errorf("the answer is not HTTP/1: %.100q", line)
	}

	headers, err := answer.ReadMIMEHeader()
	if err != nil {
		return readError(err)
	}

	if code, _, _ := strings.Cut(status, " "); code != "200" {
		return refusal(status, headers, buffered)
	}

	// The peer of an active connection sends nothing before the Select.req, so these bytes are not HSMS.
	// Bytes that arrive later cannot be told from HSMS here, and the connection judges them like those of any peer.
	if n := buffered.Buffered(); n > 0 {
		return fmt.Errorf("the 200 is followed by %d unexpected bytes", n)
	}

	return nil
}

// refusal returns the error for an answer other than 200, with the first line of its body as the reason.
//
// Without a Content-Length the body ends with the socket, so a line that is not complete is waited for until then.
// Only an error status has a reason, and a body in chunks does not start with it.
func refusal(status string, headers textproto.MIMEHeader, body io.Reader) error {
	if n, err := strconv.ParseInt(headers.Get("Content-Length"), 10, 64); err == nil {
		body = io.LimitReader(body, n)
	}

	var reason []byte
	if status >= "400" && headers.Get("Transfer-Encoding") == "" {
		reason, _, _ = bufio.NewReader(body).ReadLine()
	}

	if len(reason) == 0 {
		return fmt.Errorf("refused with %.100q", status)
	}

	return fmt.Errorf("refused with %.100q: %.200q", status, reason)
}

// header returns the header lines of the CONNECT request for the settings that are not nil.
func (s ProxySettings) header() (string, error) {
	var b strings.Builder

	for _, d := range []struct {
		field, name string
		value       *time.Duration
		mayBeZero   bool
	}{
		{"T6", "Hsms-T6", s.T6, false},
		{"T8", "Hsms-T8", s.T8, false},
		{"LinktestInterval", "Hsms-Linktest-Interval", s.LinktestInterval, true},
		{"MaxClientAway", "Hsms-Max-Client-Away", s.MaxClientAway, false},
	} {
		if d.value == nil {
			continue
		}

		if *d.value < 0 || (*d.value == 0 && !d.mayBeZero) {
			return "", fmt.Errorf("%s must not be %v", d.field, *d.value)
		}

		fmt.Fprintf(&b, "%s: %v\r\n", d.name, *d.value)
	}

	if s.LinktestFailThreshold != nil {
		if *s.LinktestFailThreshold < 1 {
			return "", errors.New("LinktestFailThreshold must be >= 1")
		}

		fmt.Fprintf(&b, "Hsms-Linktest-Fail-Threshold: %d\r\n", *s.LinktestFailThreshold)
	}

	if s.ResendUnanswered != nil {
		fmt.Fprintf(&b, "Hsms-Resend-Unanswered: %t\r\n", *s.ResendUnanswered)
	}

	return b.String(), nil
}

// dialPeer opens the socket for the peer at addr: directly, or through the proxy when one is configured.
func (c *Config) dialPeer(ctx context.Context, addr string) (net.Conn, error) {
	if c.proxyAddr == "" {
		return c.dial(ctx, "tcp", addr)
	}

	// Such an address could end the request line early and add header lines of its own.
	if strings.ContainsFunc(addr, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, fmt.Errorf("invalid address %q", addr)
	}

	conn, err := c.dial(ctx, "tcp", c.proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("proxy %s: %w", c.proxyAddr, err)
	}

	// Reads and writes know nothing of ctx, so its end becomes a deadline that has already passed.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	err = proxyConnect(conn, addr, c.proxyHeader)

	// Even after a 200 the socket is of no use then, because the deadline is set or about to be.
	// The core compares the error with the context's, so that one is returned instead of the socket's timeout.
	if !stop() {
		err = fmt.Errorf("no answer in time: %w", ctx.Err())
	}

	if err != nil {
		_ = conn.Close()

		return nil, fmt.Errorf("proxy %s: %w", c.proxyAddr, err)
	}

	return conn, nil
}
