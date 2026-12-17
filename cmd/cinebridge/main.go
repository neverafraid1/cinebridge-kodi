package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

var (
	redactTokenRe = regexp.MustCompile(`(?i)((?:x-plex-token|token|api_key|apikey|sig|signature|auth)=)[^&\s'"]+`)
	redactQueryRe = regexp.MustCompile(`(https?://[^\s'"?]+)\?[^\s'"]+`)
)

func redactSensitiveLog(msg string) string {
	msg = redactTokenRe.ReplaceAllString(msg, "${1}[REDACTED]")
	msg = redactQueryRe.ReplaceAllString(msg, "${1}?[REDACTED]")
	return msg
}

func logWarnf(format string, args ...any) {
	msg := redactSensitiveLog(fmt.Sprintf(format, args...))
	fmt.Fprintf(os.Stderr, "%s WARN %s\n", time.Now().Format(time.RFC3339), msg)
}

type session struct {
	Provider   string `json:"provider,omitempty"`
	ClientID   string
	Token      string
	LastServer string
	Scope      string
	ServerURL  string `json:"serverUrl,omitempty"`
	UserID     string `json:"userId,omitempty"`
	ServerName string `json:"serverName,omitempty"`
}

func (s session) providerKind() string {
	if s.Provider == "" {
		return media.ProviderPlex
	}
	return s.Provider
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func save(path string, s session) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(s); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	invalidateSessionCache(path)
	return nil
}

func run(ctx context.Context, dir string, output io.Writer) string {
	if os.MkdirAll(dir, 0700) != nil {
		return "storage_error"
	}
	path := filepath.Join(dir, "session.json")
	var s session
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.ClientID, err = randomID()
		if err != nil {
			return "storage_error"
		}
		if save(path, s) != nil {
			return "storage_error"
		}
	} else if err != nil || json.Unmarshal(data, &s) != nil || s.ClientID == "" {
		return "storage_error"
	}
	if s.Token != "" {
		return "saved"
	}
	token, err := linkProvider(ctx, s.providerKind(), s.ClientID, func(code string, ttl int) error {
		return json.NewEncoder(output).Encode(map[string]any{"code": code, "seconds": ttl})
	})
	if errors.Is(err, media.ErrExpired) {
		return "expired"
	}
	if err != nil {
		return "link_error"
	}
	s.Scope, err = randomID()
	if err != nil {
		return "storage_error"
	}
	s.Provider = s.providerKind()
	s.Token = token
	if save(path, s) != nil {
		return "storage_error"
	}
	return "linked"
}

func main() {
	if len(os.Args) != 3 || os.Args[1] != "serve" {
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := serve(ctx, os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "cinebridge serve:", redactSensitiveLog(err.Error()))
		os.Exit(1)
	}
}
