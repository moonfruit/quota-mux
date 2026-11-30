package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"quota-mux/internal/collect"
	"quota-mux/internal/config"
	"quota-mux/internal/service"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "quota-mux:", err)
		os.Exit(1)
	}
}
func run(parent context.Context, args []string, output io.Writer) error {
	cmd := newRootCommand(output)
	cmd.SetArgs(legacyArgs(args))
	return cmd.ExecuteContext(parent)
}

func serve(parent context.Context, path string, output io.Writer) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return errors.New("cannot bind configured listen address")
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	svc := service.New(cfg, collect.New())
	if err := svc.RestoreCache(); err != nil {
		fmt.Fprintln(output, "quota-mux:", err)
	}
	server := &http.Server{Handler: svc.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	workerDone := make(chan struct{})
	go func() { svc.Run(ctx); close(workerDone) }()
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	fmt.Fprintf(output, "quota-mux listening on http://%s\n", listener.Addr())
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-serveDone:
	}
	cancel()
	shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := server.Shutdown(shutdown); err != nil {
		_ = server.Close()
	}
	<-workerDone
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return errors.New("HTTP server stopped unexpectedly")
	}
	return nil
}
