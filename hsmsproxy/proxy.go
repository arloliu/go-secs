package hsmsproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/oomori"
)

// maxHeaderBytes limits the headers of a CONNECT, for which net/http allows some more, and the answer of a peer.
const maxHeaderBytes = 8 << 10

// errNotAllowed is the error of a dial to an address outside AllowedTargets.
var errNotAllowed = errors.New("the address is outside allowedTargets")

// Proxy accepts clients and keeps the connections to their equipments.
//
// [New] creates one, and [Proxy.Close] ends it.
// Its methods are safe to call from several goroutines at once.
type Proxy struct {
	cfg      Config
	defaults settings // of a client that sends none
	networks []netip.Prefix
	log      *slog.Logger
	server   *http.Server
	guard    memoryGuard // nil if it is off

	// lookup returns the addresses of all proxies that share the clients; it is lookupPeers, except in a test.
	lookup func(ctx context.Context) ([]string, error)

	ctx       context.Context // ends with Close, and with it the dials and the memory checks
	cancel    context.CancelFunc
	work      sync.WaitGroup // the goroutines and requests that Close waits for
	closeOnce sync.Once
	closeErr  error

	mu      sync.Mutex // taken before the mutex of a link, and never by a call from go-secs
	links   map[string]*link
	stopped bool

	// hook is set by tests only; see at.
	hook func(point string, g *leg, m *hsms.DataMessage)
}

// New creates a proxy with the settings cfg; nothing listens until [Proxy.Serve].
//
// It checks cfg and fills in nothing, so a false or a 0 that the caller set stays.
// With cfg.Memory.Guard on it starts the memory guard,
// which reads the environment variable OOMORI_MEMORY_LIMIT, so the caller calls [Proxy.Close] even without a Serve.
// If the guard cannot read the memory limits, the proxy logs a warning and runs without it.
//
// Parameters:
//   - cfg: usually [DefaultConfig] with AllowedTargets set, or the result of [LoadFile]
//   - log: receives the log lines, which never contain the body of a message; nil means [slog.Default]
//
// Returns:
//   - *Proxy: the proxy
//   - error: a setting that is not valid, or a value of OOMORI_MEMORY_LIMIT that is not
func New(cfg Config, log *slog.Logger) (*Proxy, error) {
	networks, err := cfg.check()
	if err != nil {
		return nil, fmt.Errorf("hsmsproxy: %w", err)
	}

	if log == nil {
		log = slog.Default()
	}

	p := &Proxy{
		cfg: cfg,
		defaults: settings{
			equipment:        cfg.Equipment,
			maxClientAway:    cfg.MaxClientAway,
			resendUnanswered: cfg.ResendUnanswered,
		},
		networks: networks,
		log:      log,
		links:    make(map[string]*link),
	}
	p.lookup = p.lookupPeers
	p.server = &http.Server{
		Handler:                      http.HandlerFunc(p.handle),
		DisableGeneralOptionsHandler: true, // it would answer an "OPTIONS *" past handle
		// It counts until the request has been read.
		// net/http lifts it while a request without a body waits for its answer, so a client may wait longer than this for its equipment.
		ReadTimeout:    cfg.RequestTimeout,
		MaxHeaderBytes: maxHeaderBytes,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	p.ctx, p.cancel = context.WithCancel(context.Background())

	if cfg.Memory.Guard {
		guard, err := oomori.New(oomori.WithInterval(cfg.Memory.CheckInterval), oomori.WithSafetyMargin(cfg.Memory.SafetyMargin))

		switch {
		case errors.Is(err, oomori.ErrInvalidConfig):
			p.cancel()

			return nil, fmt.Errorf("hsmsproxy: memory guard: %w", err)
		case err != nil:
			log.Warn("the memory guard is off", "error", err)
		default:
			p.watch(guard)
		}
	}

	return p, nil
}

// Serve accepts clients on ln until [Proxy.Close] is called or ln fails.
//
// It closes ln whenever it returns.
// If ln fails, the connections that are up stay until Close.
//
// Returns:
//   - error: nil after a Close, also one that came before; otherwise the error of ln
func (p *Proxy) Serve(ln net.Listener) error {
	if err := p.server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("hsmsproxy: %w", err)
	}

	return nil
}

// Close stops the proxy: it closes the listener, refuses the clients that wait, and ends every connection.
//
// It returns when all of that is done; every other call, at the same time or later, waits for the same and returns the same.
//
// Returns:
//   - error: a listener or a memory guard that failed to close; the proxy has stopped nevertheless
func (p *Proxy) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.stopped = true

		for _, l := range p.links {
			l.stop()
		}
		p.mu.Unlock()

		p.cancel()
		p.closeErr = p.server.Close()

		if p.guard != nil {
			p.closeErr = errors.Join(p.closeErr, p.guard.Close())
		}

		p.work.Wait()
	})

	return p.closeErr
}

// at does nothing, unless a test has set a hook to hold the code at point.
func (p *Proxy) at(point string, g *leg, m *hsms.DataMessage) {
	if p.hook != nil {
		p.hook(point, g, m)
	}
}

// begin counts a request that Close has to wait for.
// It returns false if the proxy stops, and the request is not counted then.
func (p *Proxy) begin() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.stopped {
		return false
	}

	p.work.Add(1)

	return true
}

// handle serves one request.
// The goroutine of a client that gets in goes on as the worker of its leg.
func (p *Proxy) handle(w http.ResponseWriter, r *http.Request) {
	if p.isQuestion(r) {
		p.answerPeer(w, r)

		return
	}

	p.at(atRequest, nil, nil)

	if !p.begin() {
		p.refuse(w, r, refusal{http.StatusServiceUnavailable, endedByStop})

		return
	}
	defer p.work.Done()

	target, asked, refused := p.request(r)
	if refused != nil {
		p.refuse(w, r, *refused)

		return
	}

	if p.cfg.Peers.Address != "" && p.elsewhere(w, r, target) {
		return
	}

	c := newCaller(asked)

	l := p.admit(target, c)
	defer p.sweep(l)

	select {
	case <-c.done:
	case <-r.Context().Done():
		if l.leave(c) {
			return
		}

		<-c.done
	}

	if c.leg == nil {
		p.refuse(w, r, c.refusal)

		return
	}

	if c.leg.equipment.settings.equipment != asked.equipment {
		l.log.Warn("the client asks for other equipment settings than those in use; they count from the next connection to the equipment on")
	}

	answered := false
	c.leg.run(func() (net.Conn, error) {
		answered = true

		return p.takeOver(w)
	})

	if !answered {
		p.refuse(w, r, c.leg.refusal())
	}
}

// request reads the target and the settings of a request, or returns why it is refused.
func (p *Proxy) request(r *http.Request) (string, settings, *refusal) {
	if r.Method != http.MethodConnect {
		return "", settings{}, &refusal{http.StatusMethodNotAllowed, "this is an HSMS proxy, which knows only CONNECT"}
	}

	// net/http takes any HTTP/1.x, and ignores a chunked body in HTTP/1.0, which the check below would miss.
	if r.Proto != "HTTP/1.1" {
		return "", settings{}, &refusal{http.StatusBadRequest, "a CONNECT has to be HTTP/1.1"}
	}

	// net/http does not watch the socket of a client whose body it has not read, so the proxy could not see it leave.
	if r.ContentLength != 0 {
		return "", settings{}, &refusal{http.StatusBadRequest, "a CONNECT has no body"}
	}

	target, err := parseTarget(r.RequestURI)
	if err != nil {
		return "", settings{}, &refusal{http.StatusBadRequest, err.Error()}
	}

	asked, err := p.defaults.with(r.Header)
	if err != nil {
		return "", settings{}, &refusal{http.StatusBadRequest, err.Error()}
	}

	return target, asked, nil
}

// refuse answers a client that does not get in, and has its socket closed.
func (p *Proxy) refuse(w http.ResponseWriter, r *http.Request, no refusal) {
	p.at(atRefuse, nil, nil)
	p.log.Warn("client refused", "client", r.RemoteAddr, "target", r.RequestURI, "status", no.status, "reason", no.reason)

	p.lastAnswer(w)

	if no.status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", http.MethodConnect)
	}

	http.Error(w, strings.ReplaceAll(no.reason, "\n", " "), no.status)
}

// lastAnswer prepares an answer after which net/http closes the socket, and limits the time to write it.
func (p *Proxy) lastAnswer(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(p.cfg.RequestTimeout))

	w.Header().Set("Connection", "close")
}

// takeOver takes the socket of a client away from net/http and answers its CONNECT with 200.
func (p *Proxy) takeOver(w http.ResponseWriter) (net.Conn, error) {
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return nil, err
	}

	// A client has nothing to say before the 200, and HSMS could not get these bytes back.
	if buffered.Reader.Buffered() > 0 {
		return conn, errors.New("it sent something before its answer")
	}

	if err = conn.SetWriteDeadline(time.Now().Add(p.cfg.RequestTimeout)); err != nil {
		return conn, err
	}

	if _, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
		return conn, err
	}

	return conn, conn.SetWriteDeadline(time.Time{})
}

// admit hands the client to the link of its target, which it creates if there is none.
func (p *Proxy) admit(target string, c *caller) *link {
	p.mu.Lock()
	defer p.mu.Unlock()

	l := p.links[target]
	if l == nil {
		l = &link{proxy: p, target: target, log: p.log.With("target", target), stopped: p.stopped}
		p.links[target] = l
	}

	l.admit(c)

	return l
}

// sweep forgets a link that nothing uses any more.
func (p *Proxy) sweep(l *link) {
	p.at(atSweep, nil, nil)

	p.mu.Lock()
	defer p.mu.Unlock()

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.unused() && p.links[l.target] == l {
		delete(p.links, l.target)
	}
}

// control refuses a dial to an address outside AllowedTargets.
// The dialer calls it with the address it is about to connect to, so after a name was resolved.
func (p *Proxy) control(_ context.Context, _, address string, _ syscall.RawConn) error {
	addr, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}

	for _, network := range p.networks {
		if network.Contains(addr.Addr().Unmap()) {
			return nil
		}
	}

	return errNotAllowed
}

// parseTarget returns the address of an equipment in the one form that serves as its key:
// an IP address as Go prints it, or a host name in lower case, and the port.
func parseTarget(s string) (string, error) {
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return "", fmt.Errorf("the target %q is not host:port", s)
	}

	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return "", fmt.Errorf("the target %q has no valid port", s)
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.Unmap().String()
	}

	return net.JoinHostPort(strings.ToLower(host), strconv.FormatUint(number, 10)), nil
}

// with returns the settings with the values that a client sent in header.
//
// A name the proxy does not know is an error,
// because an ignored setting would leave the operator with a value nobody asked for.
func (s settings) with(header http.Header) (settings, error) {
	for name, values := range header {
		if !strings.HasPrefix(name, "Hsms-") {
			continue
		}

		if len(values) != 1 {
			return settings{}, fmt.Errorf("%s: sent more than once", name)
		}

		var err error

		switch value := values[0]; name {
		case "Hsms-T6":
			s.equipment.T6, err = parseDuration(value)
		case "Hsms-T8":
			s.equipment.T8, err = parseDuration(value)
		case "Hsms-Linktest-Interval":
			// 0 turns the linktest off.
			if s.equipment.Linktest.Interval, err = time.ParseDuration(value); err == nil && s.equipment.Linktest.Interval < 0 {
				err = errors.New("must not be negative")
			}
		case "Hsms-Linktest-Fail-Threshold":
			if s.equipment.Linktest.FailThreshold, err = strconv.Atoi(value); err == nil && s.equipment.Linktest.FailThreshold < 1 {
				err = errors.New("must be at least 1")
			}
		case "Hsms-Max-Client-Away":
			s.maxClientAway, err = parseDuration(value)
		case "Hsms-Resend-Unanswered":
			s.resendUnanswered, err = strconv.ParseBool(value)
		default:
			err = errors.New("the proxy does not know this setting")
		}

		if err != nil {
			return settings{}, fmt.Errorf("%s: %w", name, err)
		}
	}

	return s, nil
}

// parseDuration parses a duration that must be positive.
func parseDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err == nil && d <= 0 {
		err = errors.New("must be positive")
	}

	return d, err
}
