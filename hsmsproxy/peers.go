package hsmsproxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

const (
	// peerPath is where a proxy answers the question of another one whether it has a target.
	peerPath = "/link"
	// peerHeader names the proxy that has the target, in a redirect.
	// It is not Location, so a client never follows a redirect of some other HTTP device.
	peerHeader = "Hsms-Proxy"
)

// lookupPeers returns the addresses of all proxies behind Peers.Address, this one included.
func (p *Proxy) lookupPeers(ctx context.Context) ([]string, error) {
	host, port, err := net.SplitHostPort(p.cfg.Peers.Address)
	if err != nil {
		return nil, err
	}

	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	for i, addr := range addrs {
		addrs[i] = net.JoinHostPort(addr, port)
	}

	return addrs, err
}

// has reports whether this proxy has a link to target.
// That includes a running dial and a link whose clean-up is not finished.
func (p *Proxy) has(target string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.links[target] != nil
}

// owner asks all peers at once whether they have target, and returns the address of the first that does.
// It returns "" if none does, and when the client leaves, whose context is client, or the proxy stops.
//
// A peer that does not answer in time counts as one that does not have the target:
// the address of a lost machine can stay in the lookup for minutes, and refusing would keep the client out as long.
// The equipment then refuses a second connection if the peer has one after all.
//
// This proxy is among those it asks, which needs no setting for its own address.
// When owner returns, every question has ended.
func (p *Proxy) owner(client context.Context, target string) string {
	ctx, cancel := context.WithTimeout(client, p.cfg.Peers.Timeout)
	defer cancel()

	// net/http does not report every socket that Close ends, so client may outlive it.
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()

	peers, err := p.lookup(ctx)
	if err != nil {
		if client.Err() == nil && p.ctx.Err() == nil {
			p.log.Warn("peers not found", "target", target, "error", err)
		}

		return ""
	}

	type answer struct {
		peer string
		has  bool
		err  error
	}

	answers := make(chan answer, len(peers))
	for _, peer := range peers {
		go func() {
			has, err := ask(ctx, peer, target)
			answers <- answer{peer, has, err}
		}()
	}

	var (
		owner  string
		silent []string
	)

	for range peers {
		a := <-answers

		if a.has && owner == "" {
			owner = a.peer
			cancel() // the other questions
		}

		if a.err != nil {
			silent = append(silent, a.peer+": "+a.err.Error())
		}
	}

	if owner == "" && len(silent) > 0 && client.Err() == nil && p.ctx.Err() == nil {
		p.log.Warn("peers did not answer", "target", target, "peers", silent)
	}

	return owner
}

// ask returns the answer of peer to the question whether it has target.
//
// It opens the socket itself, because an http.Transport goes on with a connect after its request was canceled,
// and to the address of a lost machine that takes minutes.
func ask(ctx context.Context, peer, target string) (bool, error) {
	question := url.URL{Scheme: "http", Host: peer, Path: peerPath, RawQuery: url.Values{"target": {target}}.Encode()}

	r, err := http.NewRequestWithContext(ctx, http.MethodGet, question.String(), nil)
	if err != nil {
		return false, err
	}

	conn, err := new(net.Dialer).DialContext(ctx, "tcp", peer)
	if err != nil {
		return false, err
	}

	defer func() { _ = conn.Close() }()

	// Reads and writes know nothing of ctx, so its end becomes a deadline that has already passed.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	if err = r.Write(conn); err != nil {
		return false, err
	}

	response, err := http.ReadResponse(bufio.NewReader(io.LimitReader(conn, maxHeaderBytes)), r)
	if err != nil {
		return false, err
	}

	_ = conn.Close() // first, because closing the body would read the rest of it
	_ = response.Body.Close()

	switch response.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound, http.StatusServiceUnavailable:
		return false, nil
	default:
		return false, fmt.Errorf("it answered %s", response.Status)
	}
}

// isQuestion reports whether r is the question of a peer.
func (p *Proxy) isQuestion(r *http.Request) bool {
	return p.cfg.Peers.Address != "" && r.Method == http.MethodGet && r.URL.Path == peerPath
}

// answerPeer answers the question of a peer.
func (p *Proxy) answerPeer(w http.ResponseWriter, r *http.Request) {
	target, err := parseTarget(r.URL.Query().Get("target"))

	p.lastAnswer(w)

	switch {
	case err != nil:
		w.WriteHeader(http.StatusBadRequest)
	case p.ctx.Err() != nil:
		w.WriteHeader(http.StatusServiceUnavailable)
	case p.has(target):
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// elsewhere redirects the client of a CONNECT to the peer that has its target.
// It returns false if the client is this proxy's to serve: because the target is, or is nobody's.
func (p *Proxy) elsewhere(w http.ResponseWriter, r *http.Request, target string) bool {
	mine := p.has(target)
	p.at(atLooked, nil, nil)

	if mine {
		return false
	}

	peer := p.owner(r.Context(), target)
	if peer == "" {
		p.at(atAsked, nil, nil)

		// A client that has left would take the waiting place of a newer one, and have the equipment dialed for nobody.
		return r.Context().Err() != nil
	}

	p.log.Info("client redirected", "client", r.RemoteAddr, "target", target, "peer", peer)
	p.lastAnswer(w)
	w.Header().Set(peerHeader, peer)
	w.WriteHeader(http.StatusTemporaryRedirect)

	return true
}
