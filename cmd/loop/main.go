package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/mazen160/loop/internal/loop"
)

func main() {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		select {
		case sig := <-signals:
			cancel(loop.Signal(sig.(syscall.Signal)))
		case <-ctx.Done():
		}
	}()
	code := loop.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	signal.Stop(signals)
	cancel(nil)
	os.Exit(code)
}
