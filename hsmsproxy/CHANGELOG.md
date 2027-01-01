# Changelog

All notable changes to the `github.com/arloliu/go-secs/hsmsproxy` module are documented here.
Releases are tagged `hsmsproxy/vX.Y.Z` on `main`, independently of go-secs `vX.Y.Z` tags.

## [Unreleased]

### Added

- The package `hsmsproxy`, an HSMS-SS proxy that keeps the connection to an equipment up while the client restarts.
  `New`, `Serve` and `Close` run it inside another program, such as a test; `DefaultConfig` and `LoadFile` give its settings.
- The service `cmd/hsmsproxy`, which reads its settings from a YAML file.
- Several proxies can share the clients behind one address, such as a Service of Kubernetes.
  With `peers.address` set, a proxy that does not have the equipment of a client asks the others, and redirects the client to the one that does.
  The client has to follow the redirect, which `hsmsss.WithProxy` does after go-secs v2.9.0.
