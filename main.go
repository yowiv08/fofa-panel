package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	backend "fofapanel/internal"
)

func main() {
	if err := run(); err != nil {
		slog.Error("backend stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	addr := flag.String("addr", env("FOFA_PANEL_ADDR", "127.0.0.1:8789"), "HTTP listen address")
	data := flag.String("data", env("FOFA_PANEL_DATA", "data"), "SQLite data directory")
	flag.Parse()
	ui, err := uiFiles()
	if err != nil {
		return fmt.Errorf("load embedded UI: %w", err)
	}
	store, err := backend.OpenStore(*data)
	if err != nil {
		return err
	}
	defer store.Close()
	username, password := os.Getenv("FOFA_PANEL_USERNAME"), os.Getenv("FOFA_PANEL_PASSWORD")
	if (username == "") != (password == "") {
		return errors.New("set both FOFA_PANEL_USERNAME and FOFA_PANEL_PASSWORD for initial administrator setup")
	}
	if username != "" {
		if _, err = store.InitAdmin(username, password); err != nil {
			return fmt.Errorf("initialize panel administrator: %w", err)
		}
	}
	app, err := backend.NewServer(store, backend.ServerOptions{UIFS: ui})
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = app.Close(ctx)
	}()
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: app, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	abs, _ := filepath.Abs(*data)
	slog.Info("FOFA panel ready", "url", "http://"+listener.Addr().String(), "database", filepath.Join(abs, "fofa.db"))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err = <-stopped:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err = server.Shutdown(shutdown); err != nil {
		server.Close()
		return fmt.Errorf("HTTP shutdown: %w", err)
	}
	return app.Close(shutdown)
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
