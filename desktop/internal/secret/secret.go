// SPDX-License-Identifier: AGPL-3.0-or-later
package secret

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

const service = "Selfcloud Desktop"

func NormalizeServerOrigin(server string) (string, error) {
	u, e := url.Parse(server)
	if e != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid server address")
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return (&url.URL{Scheme: scheme, Host: host}).String(), nil
}

type Store struct {
	mu          sync.Mutex
	memory      map[string]string
	unavailable bool
}

func New() *Store { return &Store{memory: map[string]string{}} }
func (s *Store) Get(server string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return s.memory[server], nil
	}
	v, e := keyring.Get(service, server)
	if errors.Is(e, keyring.ErrNotFound) {
		return "", nil
	}
	if e != nil {
		if isMissingService(e) {
			s.unavailable = true
			return s.memory[server], nil
		}
		return "", fmt.Errorf("read keychain secret: %w", e)
	}
	return v, nil
}
func (s *Store) Set(server, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		s.memory[server] = token
		return nil
	}
	if e := keyring.Set(service, server, token); e != nil {
		if !isMissingService(e) {
			return fmt.Errorf("write keychain secret: %w", e)
		}
		s.unavailable = true
		s.memory[server] = token
	}
	return nil
}
func (s *Store) Delete(server string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.memory, server)
	e := keyring.Delete(service, server)
	if errors.Is(e, keyring.ErrNotFound) {
		return nil
	}
	if e != nil {
		if isMissingService(e) {
			s.unavailable = true
			return nil
		}
		return fmt.Errorf("delete keychain secret: %w", e)
	}
	return nil
}
func (s *Store) Available() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.unavailable }

func isMissingService(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "org.freedesktop.dbus.error.servicenotfound") ||
		strings.Contains(message, "org.freedesktop.dbus.error.serviceunknown") ||
		strings.Contains(message, "org.freedesktop.secrets was not provided by any .service files") ||
		strings.Contains(message, "no keychain service")
}
