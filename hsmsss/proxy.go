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

// maxProxyRedirects is how many redirects one dial follows.
// One is the usual number, and a second one is possible when the link to the equipment ends meanwhile.
const maxProxyRedirects = 3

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
// Several proxies can share the address addr, for example behind a load balancer.
// The one that gets the request can then answer 307 and name the proxy that holds the link to the equipment in the header Hsms-Proxy.
// The dial goes on at that address, which the client has to be able to reach, with the same request and up to three times.
// Every other dial, a reconnect included, starts at addr again.
// The connect timeout covers all of it.
// With several proxies it always has to be longer than the time they take to ask each other, and should be 2 seconds or more:
// a client that gives up earlier may never get in.
//
// The connection's own timers and linktest options apply to the socket between client and proxy, and are not sent;
// settings holds the values for the proxy's side.
// The addresses that [github.com/arloliu/go-secs/v2/hsms.WithSocketObserver] reports are those of the socket to the proxy.
//
// Each proxy is dialed with the function of [WithDialer], if one is set.
// This option is for the active role only: together with [WithPassive] it is a configuration error.
// So is a host of the equipment that is empty or contains a space or a control character.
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

// invalidHost reports whether host is empty or has a character that could end a line or a word of a request.
func invalidHost(host string) bool {
	return host == "" || strings.ContainsFunc(host, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

// proxyConnect asks the proxy behind conn for a link to target.
// It returns "" once the proxy has answered 200, or the address of the proxy to ask instead.
//
// It parses the answer itself, because net/http would be linked into every program that uses this package.
func proxyConnect(conn io.ReadWriter, target, header string) (string, error) {
	request := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n" + header + "\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		return "", fmt.Errorf("send the CONNECT: %w", err)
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
		return "", readError(err)
	}

	proto, status, _ := strings.Cut(line, " ")
	if proto != "HTTP/1.1" && proto != "HTTP/1.0" {
		return "", fmt.Errorf("the answer is not HTTP/1: %.100q", line)
	}

	headers, err := answer.ReadMIMEHeader()
	if err != nil {
		return "", readError(err)
	}

	code, _, _ := strings.Cut(status, " ")
	if other := headers["Hsms-Proxy"]; code == "307" && len(other) > 0 {
		return redirect(other)
	}

	if code != "200" {
		return "", refusal(status, headers, buffered)
	}

	// The peer of an active connection sends nothing before the Select.req, so these bytes are not HSMS.
	// Bytes that arrive later cannot be told from HSMS here, and the connection judges them like those of any peer.
	if n := buffered.Buffered(); n > 0 {
		return "", fmt.Errorf("the 200 is followed by %d unexpected bytes", n)
	}

	return "", nil
}

// redirect returns the address in the values of an Hsms-Proxy header.
func redirect(values []string) (string, error) {
	if len(values) > 1 {
		return "", errors.New("the redirect names more than one proxy")
	}

	host, port, err := net.SplitHostPort(values[0])
	if number, numErr := strconv.ParseUint(port, 10, 16); err != nil || numErr != nil || number == 0 || invalidHost(host) {
		return "", fmt.Errorf("the redirect to %.100q does not name host:port", values[0])
	}

	return values[0], nil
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

	proxy, name := c.proxyAddr, "proxy "+c.proxyAddr

	for range 1 + maxProxyRedirects {
		conn, other, err := c.dialProxy(ctx, proxy, addr)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}

		if other == "" {
			return conn, nil
		}

		proxy, name = other, "proxy "+c.proxyAddr+": redirected to "+other
	}

	return nil, fmt.Errorf("%s: not followed after %d redirects", name, maxProxyRedirects)
}

// dialProxy opens a socket to the peer at addr through the proxy at proxy.
// It returns the address of another proxy instead, and no socket, if this one redirects to it.
func (c *Config) dialProxy(ctx context.Context, proxy, addr string) (net.Conn, string, error) {
	conn, err := c.dial(ctx, "tcp", proxy)
	if err != nil {
		return nil, "", err
	}

	// Reads and writes know nothing of ctx, so its end becomes a deadline that has already passed.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	other, err := proxyConnect(conn, addr, c.proxyHeader)

	// Even after a 200 the socket is of no use then, because the deadline is set or about to be.
	// The core compares the error with the context's, so that one is returned instead of the socket's timeout.
	if !stop() {
		err = fmt.Errorf("no answer in time: %w", ctx.Err())
	}

	if err != nil || other != "" {
		_ = conn.Close()

		return nil, other, err
	}

	return conn, "", nil
}
