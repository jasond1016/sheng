package config

import (
	"errors"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/preferences"

	"sheng/internal/domain"
)

const preferencesKey = "app_config"

const (
	// SecretASRAPIKey is the credential key for the configured ASR endpoint.
	SecretASRAPIKey = "asr_api_key"
	// SecretTranslateAPIKey is the credential key for the configured translation endpoint.
	SecretTranslateAPIKey = "translate_api_key"
)

// Store loads and persists application configuration.
type Store interface {
	Load() domain.AppConfig
	Save(cfg domain.AppConfig) error
}

// SecretStore loads and persists sensitive credentials such as API keys.
type SecretStore interface {
	GetSecret(key string) (string, error)
	SetSecret(key, value string) error
	DeleteSecret(key string) error
}

// KeyringSecretStore stores secrets in the OS credential manager via mygo.Secrets.
// Its methods must only be called after mygo.App.Run has started.
type KeyringSecretStore struct{}

// NewKeyringSecretStore creates a SecretStore backed by mygo.Secrets.
func NewKeyringSecretStore() *KeyringSecretStore {
	return &KeyringSecretStore{}
}

// GetSecret retrieves key from the OS credential store, returning "" when unset.
func (s *KeyringSecretStore) GetSecret(key string) (string, error) {
	v, err := mygo.Secrets.Get(key)
	if err != nil {
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return "", nil
		}
		return "", err
	}
	return string(v), nil
}

// SetSecret writes or clears key in the OS credential store.
func (s *KeyringSecretStore) SetSecret(key, value string) error {
	if strings.TrimSpace(value) == "" {
		return s.DeleteSecret(key)
	}
	return mygo.Secrets.Set(key, []byte(value))
}

// DeleteSecret removes key from the OS credential store.
func (s *KeyringSecretStore) DeleteSecret(key string) error {
	return mygo.Secrets.Delete(key)
}

// MemorySecretStore keeps secrets in memory for unit and UI tests.
type MemorySecretStore struct {
	mu   sync.Mutex
	data map[string]string
}

// NewMemorySecretStore returns an empty in-memory SecretStore.
func NewMemorySecretStore() *MemorySecretStore {
	return &MemorySecretStore{data: map[string]string{}}
}

// GetSecret returns the stored value or "" if absent.
func (s *MemorySecretStore) GetSecret(key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[key], nil
}

// SetSecret saves value under key, or deletes key when value is blank.
func (s *MemorySecretStore) SetSecret(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(value) == "" {
		delete(s.data, key)
		return nil
	}
	s.data[key] = value
	return nil
}

// DeleteSecret removes key from memory.
func (s *MemorySecretStore) DeleteSecret(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
	return nil
}

// PreferencesStore persists configuration using MyGo's preferences plugin.
type PreferencesStore struct{}

// NewPreferencesStore creates a PreferencesStore backed by user preferences.
func NewPreferencesStore() *PreferencesStore {
	return &PreferencesStore{}
}

// Load returns the stored configuration merged with defaults.
func (s *PreferencesStore) Load() domain.AppConfig {
	cfg := domain.DefaultConfig()
	preferences.Get(preferencesKey, &cfg)
	return cfg.Normalize()
}

// Save normalizes and writes cfg to user preferences.
func (s *PreferencesStore) Save(cfg domain.AppConfig) error {
	return preferences.Set(preferencesKey, cfg.Normalize())
}

// MemoryStore is an in-memory Store intended for unit and UI tests.
type MemoryStore struct {
	mu  sync.Mutex
	cfg domain.AppConfig
}

// NewMemoryStore initializes a MemoryStore with normalized configuration.
func NewMemoryStore(initial domain.AppConfig) *MemoryStore {
	return &MemoryStore{cfg: initial.Normalize()}
}

// Load returns a copy of the stored configuration.
func (s *MemoryStore) Load() domain.AppConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Normalize()
}

// Save normalizes and stores cfg in memory.
func (s *MemoryStore) Save(cfg domain.AppConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg.Normalize()
	return nil
}
