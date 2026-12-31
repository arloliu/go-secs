// Command hsmsproxy is the HSMS proxy as a service:
// it keeps the HSMS connections to the equipments up while their clients restart.
//
//	hsmsproxy -config proxy.yaml
//
// It writes its log to stderr, one JSON object per line.
// SIGTERM and SIGINT stop it, which drops every connection; it then ends with status 0.
//
// The README of the module describes the settings, and what an operator has to know.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/arloliu/go-secs/hsmsproxy"
)

func main() {
	config := flag.String("config", "", "the YAML `file` with the settings (required)")
	flag.Parse()

	if *config == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	err := run(ctx, *config, log)
	stop()

	if err != nil {
		log.Error("the proxy failed", "error", err)
		os.Exit(1)
	}
}

// run serves until ctx ends, and then returns nil.
func run(ctx context.Context, config string, log *slog.Logger) error {
	cfg, err := hsmsproxy.LoadFile(config)
	if err != nil {
		return err
	}

	p, err := hsmsproxy.New(cfg, log)
	if err != nil {
		return err
	}

	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return errors.Join(err, p.Close())
	}

	stop := context.AfterFunc(ctx, func() { _ = p.Close() })
	defer stop()

	log.Info("listening", "address", ln.Addr().String())

	err = p.Serve(ln)

	return errors.Join(err, p.Close()) // waits for the Close above, if that is under way
}
