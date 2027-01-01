// Package hsmsproxy keeps the HSMS connection to an equipment up while the client restarts.
//
// A factory program that talks HSMS to equipment has to restart now and then, and the equipment sees its link drop each time.
// The proxy sits between the two.
// The client can disconnect and come back within a time limit, and the equipment sees one HSMS link that never dropped.
// Messages from the equipment wait for the client meanwhile.
//
// A client names its equipment in an HTTP CONNECT and starts HSMS on the same socket after a 200.
// With go-secs that is one option, [github.com/arloliu/go-secs/v2/hsmsss.WithProxy].
// One proxy serves any number of equipments through one port.
// Several proxies can share the clients, and redirect each one to the proxy that has its equipment.
//
// # Service and package
//
// The command cmd/hsmsproxy is the service for production.
// It runs apart from the client, because a proxy inside the client's process ends with it and keeps nothing up.
// The package is for tests of client programs, which can run a proxy of their own:
//
//	cfg := hsmsproxy.DefaultConfig()
//	cfg.AllowedTargets = []string{"127.0.0.1/32"}
//	cfg.MaxClientAway = 2 * time.Second
//	cfg.Memory.Guard = false // it would watch the whole test process
//
//	p, err := hsmsproxy.New(cfg, slog.Default())
//	if err != nil {
//		return err
//	}
//	defer p.Close()
//
//	ln, err := net.Listen("tcp", "127.0.0.1:0") // ln.Addr() goes to hsmsss.WithProxy
//	if err != nil {
//		return err
//	}
//	go p.Serve(ln)
//
// The package keeps no state outside a [Proxy], handles no signal and never ends the process,
// so a test can run several proxies side by side, and restart one.
//
// # What passes and what does not
//
// Data messages pass unchanged: session ID, System Bytes, W-bit and body.
// The proxy never decodes a body and never answers a data message itself.
// Control messages belong to one connection (SEMI E37), so each side has its own Select and its own linktests.
//
// The README of the module says what an operator has to know, such as when a message can arrive twice.
package hsmsproxy
