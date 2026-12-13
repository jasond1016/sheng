package ptt

import (
	"errors"
	"strings"
	"sync"

	"github.com/egoist/mygo"

	"sheng/internal/config"
)

const pttSecretService = "com.sheng.key"

var mainSecretServices = []string{
	"com.sheng.live",
	"sheng-live",
}

// SecretProvider retrieves and persists PTT's own ASR and translation API keys,
// with a read-only helper to import credentials from the main application on request.
type SecretProvider interface {
	GetASRAPIKey() string
	GetTranslateAPIKey() string
	SetASRAPIKey(val string) error
	SetTranslateAPIKey(val string) error
	ReadMainSecrets() (asrKey, translateKey string)
}

// KeyringSecrets stores Sheng Key credentials under service "com.sheng.key".
type KeyringSecrets struct{}

// NewKeyringSecrets constructs a KeyringSecrets provider.
func NewKeyringSecrets() *KeyringSecrets {
	return &KeyringSecrets{}
}

// GetASRAPIKey reads the Sheng Key ASR API key from the OS credential store.
func (k *KeyringSecrets) GetASRAPIKey() string {
	return getServiceSecret(pttSecretService, config.SecretASRAPIKey)
}

// GetTranslateAPIKey reads the Sheng Key translation API key from the OS credential store.
func (k *KeyringSecrets) GetTranslateAPIKey() string {
	return getServiceSecret(pttSecretService, config.SecretTranslateAPIKey)
}

// SetASRAPIKey persists or deletes the PTT ASR API key.
func (k *KeyringSecrets) SetASRAPIKey(val string) error {
	return setServiceSecret(pttSecretService, config.SecretASRAPIKey, val)
}

// SetTranslateAPIKey persists or deletes the PTT translation API key.
func (k *KeyringSecrets) SetTranslateAPIKey(val string) error {
	return setServiceSecret(pttSecretService, config.SecretTranslateAPIKey, val)
}

// ReadMainSecrets reads API keys from the main app's credential store without modifying them.
func (k *KeyringSecrets) ReadMainSecrets() (asrKey, translateKey string) {
	for _, svc := range mainSecretServices {
		if asrKey == "" {
			asrKey = getServiceSecret(svc, config.SecretASRAPIKey)
		}
		if translateKey == "" {
			translateKey = getServiceSecret(svc, config.SecretTranslateAPIKey)
		}
	}
	return asrKey, translateKey
}

func getServiceSecret(service, key string) string {
	v, err := mygo.Secrets.Service(service).Get(key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(v))
}

func setServiceSecret(service, key, val string) error {
	trimmed := strings.TrimSpace(val)
	svc := mygo.Secrets.Service(service)
	if trimmed == "" {
		err := svc.Delete(key)
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return nil
		}
		return err
	}
	return svc.Set(key, []byte(trimmed))
}

// MemorySecrets is an in-memory SecretProvider for unit tests.
type MemorySecrets struct {
	mu            sync.Mutex
	MainASR       string
	MainTranslate string
	ASR           string
	Translate     string
}

// NewMemorySecrets returns an empty MemorySecrets store.
func NewMemorySecrets() *MemorySecrets {
	return &MemorySecrets{}
}

// GetASRAPIKey returns the stored PTT ASR API key.
func (m *MemorySecrets) GetASRAPIKey() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.TrimSpace(m.ASR)
}

// GetTranslateAPIKey returns the stored PTT translation API key.
func (m *MemorySecrets) GetTranslateAPIKey() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.TrimSpace(m.Translate)
}

// SetASRAPIKey updates the PTT ASR API key in memory.
func (m *MemorySecrets) SetASRAPIKey(val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ASR = strings.TrimSpace(val)
	return nil
}

// SetTranslateAPIKey updates the PTT translation API key in memory.
func (m *MemorySecrets) SetTranslateAPIKey(val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Translate = strings.TrimSpace(val)
	return nil
}

// ReadMainSecrets returns the simulated main app keys without altering PTT keys.
func (m *MemorySecrets) ReadMainSecrets() (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.TrimSpace(m.MainASR), strings.TrimSpace(m.MainTranslate)
}
