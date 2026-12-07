// Package tailnet serves the API on the owner's tailnet through an embedded
// Tailscale node, so the page is reachable from the owner's other devices
// and from machines that run `osmia client`. Tailnet membership is the only
// access control.
package tailnet

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"

	"tailscale.com/tsnet"
)

// Serve joins the tailnet as hostname, keeping the node's state under root,
// and serves handler on ports 80 and 443 until the context ends. HTTPS uses
// the tailnet's own certificate for the node. The first run prints
// a login link through the logger unless TS_AUTHKEY is set.
func Serve(ctx context.Context, root, hostname string, handler http.Handler, log *slog.Logger) error {
	node := &tsnet.Server{Dir: filepath.Join(root, "tailnet"), Hostname: hostname, UserLogf: func(format string, args ...any) {
		log.Info(fmt.Sprintf(format, args...))
	}}
	defer node.Close()
	listener, err := node.Listen("tcp", ":80")
	if err != nil {
		return fmt.Errorf("join the tailnet as %s: %w", hostname, err)
	}
	server := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		<-ctx.Done()
		server.Close()
	}()
	if secure, err := node.ListenTLS("tcp", ":443"); err != nil {
		log.Warn("the tailnet listener serves no HTTPS, so the page's microphone is unavailable there", "error", err.Error())
	} else {
		go server.Serve(secure)
	}
	log.Info("listening on the tailnet", "hostname", hostname)
	if err := server.Serve(listener); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}
