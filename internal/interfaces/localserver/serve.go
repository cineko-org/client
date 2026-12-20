package localserver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

const shutdownGrace = 5 * time.Second

// Serve runs handler on listener until ctx ends. Request contexts descend
// from ctx, so long-lived event streams end with it and shutdown does not
// wait for the browser to disconnect.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	served := make(chan struct{})
	// #nosec G118 -- this shutdown watcher exits on either the server or caller context.
	go func() {
		select {
		case <-ctx.Done():
			shutdownContext, cancel := context.WithTimeout(context.Background(), shutdownGrace)
			defer cancel()
			if server.Shutdown(shutdownContext) != nil {
				_ = server.Close()
			}
		case <-served:
		}
	}()
	err := server.Serve(listener)
	close(served)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
