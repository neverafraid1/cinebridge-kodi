package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServiceLifecycle(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, dir) }()
	path := filepath.Join(dir, "service.sock")
	deadline := time.Now().Add(3 * time.Second)
	var c net.Conn
	for time.Now().Before(deadline) {
		var e error
		c, e = net.Dial("unix", path)
		if e == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c == nil {
		t.Fatal("service did not start")
	}
	if mode, err := os.Stat(path); err != nil || mode.Mode().Perm() != 0600 {
		t.Fatal(mode, err)
	}
	if err := serve(context.Background(), dir); err == nil {
		t.Fatal("second server acquired lock")
	}
	if err := json.NewEncoder(c).Encode(serviceRequest{Action: "home"}); err != nil {
		t.Fatal(err)
	}
	var v view
	if err := json.NewDecoder(c).Decode(&v); err != nil || v.Status != "login" {
		t.Fatal(v, err)
	}
	c.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown hung")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("socket remains", err)
	}
}

func TestLongProfileSocket(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("a", 70), strings.Repeat("b", 70))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := serviceSocketPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(path) > 100 || path == filepath.Join(dir, "service.sock") {
		t.Fatal("invalid fallback path")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, dir) }()
	deadline := time.Now().Add(3 * time.Second)
	var c net.Conn
	for time.Now().Before(deadline) {
		var e error
		c, e = net.Dial("unix", path)
		if e == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c == nil {
		cancel()
		t.Fatal("long-path service did not start")
	}
	c.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("service shutdown hung")
	}
}
