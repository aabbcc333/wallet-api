package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/aabbcc333/wallet-api/internal/httpapi"
	"github.com/aabbcc333/wallet-api/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(logger); err != nil {
		logger.Error("startup or shutdown failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	defaultAddr := "127.0.0.1:8080"
	if port := os.Getenv("PORT"); port != "" {
		defaultAddr = net.JoinHostPort("0.0.0.0", port)
	}
	addr := flag.String("addr", defaultAddr, "listen address; non-loopback requires TLS or a trusted HTTPS proxy")
	dbPath := flag.String("db", ".local/wallet.db", "SQLite database file")
	authPath := flag.String("auth", ".local/clients.json", "private JSON credentials file")
	demo := flag.Bool("demo", false, "initialize local demo credentials if absent")
	cert := flag.String("tls-cert", "", "TLS certificate file")
	key := flag.String("tls-key", "", "TLS private key file")
	proxy := flag.Bool("behind-proxy", false, "trust a hosting platform to terminate public HTTPS; restrict direct access to this listener")
	flag.Parse()
	if err := validateListen(*addr, *cert, *key, *demo, *proxy); err != nil {
		return err
	}
	if *demo {
		if err := initDemo(*authPath); err != nil {
			return err
		}
	}
	clients, err := loadConfiguredClients(*authPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := store.Open(ctx, *dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer s.Close()
	api, err := httpapi.New(s, clients, logger)
	if err != nil {
		return err
	}
	if err := api.EnablePlayground(); err != nil {
		return fmt.Errorf("initialize playground: %w", err)
	}
	defer api.ClosePlayground()
	server := &http.Server{
		Addr: *addr, Handler: api, ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 8 << 10,
	}
	done := make(chan error, 1)
	go func() {
		if *cert != "" {
			done <- server.ListenAndServeTLS(*cert, *key)
		} else {
			done <- server.ListenAndServe()
		}
	}()
	logger.Info("wallet starting", "address", *addr, "tls", *cert != "", "demo", *demo)
	select {
	case err = <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err = server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		return nil
	}
}

func validateListen(addr, cert, key string, demo, proxy bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("address must use host:port syntax")
	}
	ip := net.ParseIP(host)
	loopback := ip != nil && ip.IsLoopback()
	if (cert == "") != (key == "") {
		return errors.New("configure both TLS certificate and key")
	}
	if demo && !loopback {
		return errors.New("demo mode only listens on a loopback IP")
	}
	if !loopback && cert == "" && !proxy {
		return errors.New("non-loopback listeners require TLS or an explicitly trusted HTTPS proxy")
	}
	return nil
}

func initDemo(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	clients := make([]httpapi.Client, 0, 3)
	for _, id := range []string{"alice", "bob", "cashier"} {
		var token [32]byte
		_, _ = rand.Read(token[:])
		clients = append(clients, httpapi.Client{ID: id, Token: hex.EncodeToString(token[:]), CanDeposit: id == "cashier"})
	}
	data, err := json.MarshalIndent(clients, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(append(data, '\n'))
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func loadClients(path string) ([]httpapi.Client, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("credentials file unavailable; provide -auth or use -demo locally")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 65536 {
		return nil, errors.New("credentials must be a private regular file (chmod 600), at most 64 KiB")
	}
	return decodeClients(io.LimitReader(f, 65537))
}

func loadConfiguredClients(path string) ([]httpapi.Client, error) {
	if raw, ok := os.LookupEnv("WALLET_CLIENTS_JSON"); ok {
		if len(raw) > 65536 {
			return nil, errors.New("credentials configuration exceeds 64 KiB")
		}
		return decodeClients(strings.NewReader(raw))
	}
	return loadClients(path)
}

func decodeClients(reader io.Reader) ([]httpapi.Client, error) {
	var clients []httpapi.Client
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&clients); err != nil {
		return nil, errors.New("invalid credentials configuration")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("invalid credentials configuration")
	}
	return clients, nil
}
