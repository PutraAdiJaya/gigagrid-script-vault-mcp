package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"

	"github.com/gofrs/flock"
	"github.com/zalando/go-keyring"
)

const ServiceName = "scriptvault"

var ErrNotFound = errors.New("secret not found")

var secretNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

func ValidateName(name string) error {
	if !secretNameRe.MatchString(name) {
		return fmt.Errorf("invalid secret name %q: must match ^[A-Za-z_][A-Za-z0-9_]{0,63}$", name)
	}
	return nil
}

type Provider interface {
	Get(name string) (string, error)
	Set(name, value string) error
	Delete(name string) error
	List() ([]string, error)
}

// KeyringProvider stores secret values in the OS keychain (Windows Credential Manager,
// macOS Keychain, Linux Secret Service) and tracks only secret names in secrets.json.
type KeyringProvider struct {
	home    string
	service string
}

func NewKeyringProvider(home string) *KeyringProvider {
	return &KeyringProvider{home: home, service: ServiceName}
}

func (k *KeyringProvider) Get(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	v, err := keyring.Get(k.service, name)
	if err != nil {
		if errors.Is(err, keyring.ErrNotFound) {
			return "", ErrNotFound
		}
		return "", err
	}
	return v, nil
}

func (k *KeyringProvider) Set(name, value string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if err := keyring.Set(k.service, name, value); err != nil {
		return err
	}
	return k.updateIndex(func(names map[string]bool) {
		names[name] = true
	})
}

func (k *KeyringProvider) Delete(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	err := keyring.Delete(k.service, name)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	_ = k.updateIndex(func(names map[string]bool) {
		delete(names, name)
	})
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNotFound
	}
	return nil
}

func (k *KeyringProvider) List() ([]string, error) {
	names, err := k.loadIndex()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

func (k *KeyringProvider) indexPath() string {
	return filepath.Join(k.home, "secrets.json")
}

func (k *KeyringProvider) loadIndex() (map[string]bool, error) {
	res := make(map[string]bool)
	data, err := os.ReadFile(k.indexPath())
	if err != nil {
		if os.IsNotExist(err) {
			return res, nil
		}
		return nil, err
	}
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	for _, n := range list {
		res[n] = true
	}
	return res, nil
}

func (k *KeyringProvider) updateIndex(fn func(map[string]bool)) error {
	if err := os.MkdirAll(k.home, 0o700); err != nil {
		return err
	}
	fl := flock.New(filepath.Join(k.home, ".secrets.lock"))
	if err := fl.Lock(); err != nil {
		return err
	}
	defer func() { _ = fl.Unlock() }()

	names, err := k.loadIndex()
	if err != nil {
		names = make(map[string]bool)
	}
	fn(names)
	list := make([]string, 0, len(names))
	for n := range names {
		list = append(list, n)
	}
	sort.Strings(list)
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(k.home, "secrets.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	_ = tmp.Sync()
	_ = tmp.Close()
	_ = os.Chmod(tmpName, 0o600)
	return os.Rename(tmpName, k.indexPath())
}

// MemoryProvider is an in-memory secret provider for tests and headless CI.
type MemoryProvider struct {
	mu   sync.RWMutex
	data map[string]string
}

func NewMemoryProvider(initial map[string]string) *MemoryProvider {
	cp := make(map[string]string, len(initial))
	for k, v := range initial {
		cp[k] = v
	}
	return &MemoryProvider{data: cp}
}

func (m *MemoryProvider) Get(name string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[name]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (m *MemoryProvider) Set(name, value string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[name] = value
	return nil
}

func (m *MemoryProvider) Delete(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.data[name]; !ok {
		return ErrNotFound
	}
	delete(m.data, name)
	return nil
}

func (m *MemoryProvider) List() ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.data))
	for k := range m.data {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}
