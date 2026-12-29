package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
)

// Module represents a lifecycle-managed component of the daemon.
type Module interface {
	Name() string
	Run(ctx context.Context) error
}

type funcModule struct {
	name string
	fn   func(ctx context.Context) error
}

func (m funcModule) Name() string                  { return m.name }
func (m funcModule) Run(ctx context.Context) error { return m.fn(ctx) }

type httpServerModule struct {
	name   string
	addr   string
	server *http.Server
}

func (m httpServerModule) Name() string { return m.name }

func (m httpServerModule) Run(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		log.Printf("[Daemon] %s listening on %s", m.name, m.addr)
		if err := m.server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("%s: %w", m.name, err)
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), httpShutdownTimout)
		defer cancel()
		if err := m.server.Shutdown(shutdownCtx); err != nil {
			log.Printf("[Daemon] %s shutdown error: %v", m.name, err)
		}
		return <-errCh
	case err := <-errCh:
		return err
	}
}

func runModules(ctx context.Context, stop context.CancelFunc, modules []Module) {
	var wg sync.WaitGroup
	for _, mod := range modules {
		mod := mod
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := mod.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("[Daemon] module %s failed: %v", mod.Name(), err)
				stop()
			}
		}()
	}

	<-ctx.Done()
	wg.Wait()
}
