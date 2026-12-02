package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListenerPolicy(t *testing.T) {
	for _, tt := range []struct {
		addr, cert, key string
		demo, valid     bool
	}{
		{"127.0.0.1:8080", "", "", true, true},
		{"[::1]:8080", "", "", false, true},
		{"0.0.0.0:8080", "", "", false, false},
		{":8080", "", "", false, false},
		{"0.0.0.0:8080", "cert", "key", false, true},
		{"0.0.0.0:8080", "cert", "key", true, false},
		{"127.0.0.1:8080", "cert", "", false, false},
		{"invalid", "", "", false, false},
	} {
		if err := validateListen(tt.addr, tt.cert, tt.key, tt.demo, false); (err == nil) != tt.valid {
			t.Errorf("%+v: %v", tt, err)
		}
	}
}

func TestHostedConfiguration(t *testing.T) {
	if err := validateListen("0.0.0.0:8080", "", "", false, true); err != nil {
		t.Fatal(err)
	}
	if err := validateListen("0.0.0.0:8080", "", "", true, true); err == nil {
		t.Fatal("proxy flag must not expose demo mode")
	}
	t.Setenv("WALLET_CLIENTS_JSON", `[{"id":"reviewer","token":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","can_deposit":false}]`)
	clients, err := loadConfiguredClients("missing-file")
	if err != nil || len(clients) != 1 || clients[0].ID != "reviewer" || clients[0].CanDeposit {
		t.Fatalf("hosted credentials: %+v, %v", clients, err)
	}
	t.Setenv("WALLET_CLIENTS_JSON", "")
	if _, err = loadConfiguredClients("missing-file"); err == nil {
		t.Fatal("empty configured secret accepted")
	}
	t.Setenv("WALLET_CLIENTS_JSON", `[{"id":"reviewer","unexpected":true}]`)
	if _, err = loadConfiguredClients("missing-file"); err == nil {
		t.Fatal("unknown secret field accepted")
	}
}

func TestPrivateDemoCredentialsPersistAndFailClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "clients.json")
	if _, err := loadClients(path); err == nil {
		t.Fatal("missing credentials accepted")
	}
	if err := initDemo(path); err != nil {
		t.Fatal(err)
	}
	clients, err := loadClients(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(clients) != 3 || clients[0].CanDeposit || clients[1].CanDeposit || !clients[2].CanDeposit {
		t.Fatal("wrong demo permissions")
	}
	if clients[0].Token == clients[1].Token || len(clients[0].Token) != 64 {
		t.Fatal("invalid generated tokens")
	}
	if err := initDemo(path); err != nil {
		t.Fatal(err)
	}
	again, err := loadClients(path)
	if err != nil {
		t.Fatal(err)
	}
	if again[0].Token != clients[0].Token {
		t.Fatal("credentials changed on restart")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadClients(path); err == nil {
		t.Fatal("publicly readable credentials accepted")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`[{"id":"alice","token":"a"}] {}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadClients(path); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}
