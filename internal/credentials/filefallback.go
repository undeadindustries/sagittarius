package credentials

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/config"

	"golang.org/x/crypto/scrypt"
)

const (
	fileCredentialsName = "sagittarius-credentials.json"
	scryptPassword      = "sagittarius-oauth"
	scryptSaltSuffix    = "sagittarius"
)

// fileStore implements Store using an AES-256-GCM encrypted JSON file.
// Format mirrors fork FileKeychain for cross-tool compatibility.
type fileStore struct {
	service    string
	path       string
	key        []byte
	legacyKeys [][]byte
}

var (
	fileStoreCfgMu  sync.Mutex
	sharedFileStore *fileStore
	// fileStoreMu serializes access to the shared on-disk credentials file.
	// fileStore instances are created per call (sharedEncryptedFileStore returns
	// a fresh struct sharing the same path), so the guard must be package-global,
	// not per-instance, to serialize concurrent writers of the same file. It is
	// an RWMutex so concurrent reads (Get) no longer block behind one another's
	// disk I/O; writers (Set/Delete) still take the exclusive lock.
	fileStoreMu               sync.RWMutex
	credentialsPathForTesting string
)

// SetCredentialsPathForTesting overrides ~/.sagittarius/sagittarius-credentials.json for tests.
func SetCredentialsPathForTesting(path string) {
	fileStoreCfgMu.Lock()
	defer fileStoreCfgMu.Unlock()
	credentialsPathForTesting = path
	sharedFileStore = nil
}

func resetSharedFileStore() {
	fileStoreCfgMu.Lock()
	defer fileStoreCfgMu.Unlock()
	credentialsPathForTesting = ""
	sharedFileStore = nil
}

func sharedEncryptedFileStore(service string) (*fileStore, error) {
	fileStoreCfgMu.Lock()
	cached := sharedFileStore
	testPath := credentialsPathForTesting
	fileStoreCfgMu.Unlock()

	if cached == nil {
		var path string
		if testPath != "" {
			path = testPath
		} else {
			if testsIsolatedFromRealCredentials() && os.Getenv("SAGITTARIUS_HOME") == "" {
				return nil, errors.New("credentials: test binary must set SAGITTARIUS_HOME (or SetCredentialsPathForTesting) instead of using the real home")
			}
			dir, err := config.ResolveSagittariusDir()
			if err != nil {
				return nil, fmt.Errorf("resolve sagittarius dir: %w", err)
			}
			path = filepath.Join(dir, fileCredentialsName)
		}
		primaryKey, legacyKeys, err := deriveFileEncryptionKeys()
		if err != nil {
			return nil, err
		}
		built := &fileStore{
			path:       path,
			key:        primaryKey,
			legacyKeys: legacyKeys,
		}
		fileStoreCfgMu.Lock()
		if sharedFileStore == nil && credentialsPathForTesting == testPath {
			sharedFileStore = built
		}
		if sharedFileStore != nil {
			cached = sharedFileStore
		} else {
			cached = built
		}
		fileStoreCfgMu.Unlock()
	}

	return &fileStore{
		service:    service,
		path:       cached.path,
		key:        cached.key,
		legacyKeys: cached.legacyKeys,
	}, nil
}

// deriveFileEncryptionKeys derives the primary key from os/user (stable under
// launchd/systemd where $USER may be unset) plus fallback keys from legacy
// environment/home-directory salts so existing credential files continue to
// decrypt seamlessly.
func deriveFileEncryptionKeys() ([]byte, [][]byte, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return nil, nil, fmt.Errorf("hostname: %w", err)
	}
	candidates := candidateUsernames()
	if len(candidates) == 0 {
		return nil, nil, errors.New("credentials: cannot determine current user")
	}
	primary, err := deriveSaltKey(hostname, candidates[0])
	if err != nil {
		return nil, nil, err
	}
	var fallbacks [][]byte
	for _, alt := range candidates[1:] {
		if k, kErr := deriveSaltKey(hostname, alt); kErr == nil {
			fallbacks = append(fallbacks, k)
		}
	}
	return primary, fallbacks, nil
}

func deriveSaltKey(hostname, username string) ([]byte, error) {
	salt := hostname + "-" + username + "-" + scryptSaltSuffix
	return scrypt.Key([]byte(scryptPassword), []byte(salt), 16384, 8, 1, 32)
}

func candidateUsernames() []string {
	var list []string
	add := func(v string) {
		if v == "" {
			return
		}
		for _, existing := range list {
			if existing == v {
				return
			}
		}
		list = append(list, v)
	}
	if u, err := user.Current(); err == nil && u != nil {
		add(u.Username)
	}
	add(os.Getenv("USER"))
	add(os.Getenv("USERNAME"))
	if home, err := os.UserHomeDir(); err == nil {
		add(home)
	}
	return list
}

func (f *fileStore) Get(_ context.Context, account string) (string, error) {
	fileStoreMu.RLock()
	defer fileStoreMu.RUnlock()

	data, err := f.loadData()
	if err != nil {
		return "", err
	}
	if svc, ok := data[f.service]; ok {
		if val, ok := svc[account]; ok {
			return val, nil
		}
	}
	return "", nil
}

func (f *fileStore) Set(_ context.Context, account, value string) error {
	fileStoreMu.Lock()
	defer fileStoreMu.Unlock()

	data, err := f.loadData()
	if err != nil {
		return err
	}
	if data[f.service] == nil {
		data[f.service] = map[string]string{}
	}
	data[f.service][account] = value
	return f.saveData(data)
}

func (f *fileStore) Delete(_ context.Context, account string) error {
	fileStoreMu.Lock()
	defer fileStoreMu.Unlock()

	data, err := f.loadData()
	if err != nil {
		return err
	}
	svc, ok := data[f.service]
	if !ok {
		return nil
	}
	if _, ok := svc[account]; !ok {
		return nil
	}
	delete(svc, account)
	if len(svc) == 0 {
		delete(data, f.service)
	}
	if len(data) == 0 {
		if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove credentials file: %w", err)
		}
		return nil
	}
	return f.saveData(data)
}

func (f *fileStore) Available(context.Context) bool {
	return true
}

func (f *fileStore) loadData() (map[string]map[string]string, error) {
	raw, err := os.ReadFile(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]map[string]string{}, nil
		}
		return nil, fmt.Errorf("read credentials file: %w", err)
	}
	plain, err := decryptFilePayload(raw, f.key)
	if err != nil {
		for _, legacyKey := range f.legacyKeys {
			if p, lErr := decryptFilePayload(raw, legacyKey); lErr == nil {
				plain = p
				err = nil
				break
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("decrypt credentials at %s: %w", f.path, err)
	}
	var data map[string]map[string]string
	if err := json.Unmarshal(plain, &data); err != nil {
		return nil, fmt.Errorf("parse credentials json: %w", err)
	}
	if data == nil {
		return map[string]map[string]string{}, nil
	}
	return data, nil
}

func (f *fileStore) saveData(data map[string]map[string]string) error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create credentials dir: %w", err)
	}
	plain, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal credentials: %w", err)
	}
	encrypted, err := encryptFilePayload(plain, f.key)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sag-cred-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp credentials file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp credentials file: %w", err)
	}
	if _, err := tmp.Write(encrypted); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp credentials file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp credentials file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp credentials file: %w", err)
	}
	if err := os.Rename(tmpPath, f.path); err != nil {
		return fmt.Errorf("rename credentials file: %w", err)
	}
	cleanup = false
	return nil
}

func encryptFilePayload(plain, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, 16)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	iv := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return nil, fmt.Errorf("random iv: %w", err)
	}
	ciphertext := gcm.Seal(nil, iv, plain, nil)
	authTag := ciphertext[len(ciphertext)-gcm.Overhead():]
	encrypted := ciphertext[:len(ciphertext)-gcm.Overhead()]
	out := hex.EncodeToString(iv) + ":" + hex.EncodeToString(authTag) + ":" + hex.EncodeToString(encrypted)
	return []byte(out), nil
}

func decryptFilePayload(raw, key []byte) ([]byte, error) {
	ivHex, rest, ok := strings.Cut(string(raw), ":")
	if !ok {
		return nil, errors.New("invalid encrypted data format")
	}
	tagHex, encHex, ok := strings.Cut(rest, ":")
	if !ok {
		return nil, errors.New("invalid encrypted data format")
	}
	iv, err := hex.DecodeString(ivHex)
	if err != nil {
		return nil, fmt.Errorf("decode iv: %w", err)
	}
	authTag, err := hex.DecodeString(tagHex)
	if err != nil {
		return nil, fmt.Errorf("decode auth tag: %w", err)
	}
	encrypted, err := hex.DecodeString(encHex)
	if err != nil {
		return nil, fmt.Errorf("decode ciphertext: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, 16)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	ciphertext := append(append([]byte{}, encrypted...), authTag...)
	plain, err := gcm.Open(nil, iv, ciphertext, nil)
	if err != nil {
		return nil, errors.New("unable to authenticate data")
	}
	return plain, nil
}
