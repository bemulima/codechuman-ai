//go:build integration && unix

// Package testpg starts private disposable PostgreSQL instances for integration tests.
package testpg

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

// Start runs a disposable server on a private Unix socket. It does not read
// a connection string or migrate the developer's running database.
func Start(t *testing.T, schema string) (string, *sql.DB) {
	t.Helper()
	t.Setenv("LC_ALL", "C")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	init := exec.CommandContext(ctx, "initdb", "-D", data, "-U", "cai_test", "--no-sync", "--auth-local=trust", "--auth-host=reject", "--locale=C", "--encoding=UTF8")
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v\n%s", err, out)
	}
	logPath := filepath.Join(dir, "database.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	server := exec.CommandContext(ctx, "postgres", "-D", data, "-k", dir, "-c", "listen_addresses=", "-c", "unix_socket_permissions=0700", "-p", "5432")
	server.Stderr, server.Stdout = log, log
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { _ = server.Wait(); close(stopped) }()
	t.Cleanup(func() {
		_ = server.Process.Signal(os.Interrupt)
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			cancel()
			<-stopped
		}
	})
	db := Connect(t, dir)
	deadline := time.Now().Add(15 * time.Second)
	for {
		err := db.PingContext(ctx)
		if err == nil {
			break
		}
		select {
		case <-stopped:
			out, _ := os.ReadFile(logPath)
			t.Fatalf("postgres stopped: %s", out)
		case <-time.After(20 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
		}
	}
	var socket string
	if err := db.QueryRowContext(ctx, "SHOW unix_socket_directories").Scan(&socket); err != nil || socket != dir {
		t.Fatalf("unexpected test database: %q, %v", socket, err)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		t.Fatal(err)
	}
	return dir, db
}

// Connect opens another pool on the same private test socket.
func Connect(t *testing.T, dir string) *sql.DB {
	t.Helper()
	dsn := "postgres://cai_test@/postgres?port=5432&sslmode=disable&host=" + url.QueryEscape(dir)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
