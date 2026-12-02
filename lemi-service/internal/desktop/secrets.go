package desktop

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
)

// secrets.db（docs/desktop.md §2.3）：远程服务器的会话令牌与受信证书指纹。
// 整个文件用本机内核主密钥（kernel/master.key）经 HKDF 派生的子密钥做 AES-256-GCM 加密，权限 0600。
// 格式：8 字节魔数 "LEMISEC1" + 12 字节随机数 + 密文（JSON）。附加数据固定为 secretsAAD。
// 只写不读：这里的值只在核心内部使用，任何 RPC 都不返回它们，也不写日志。

const (
	secretsMagic = "LEMISEC1"
	secretsInfo  = "lemi/desktop/secrets/v1"
	secretsAAD   = "lemi-desktop-secrets"
)

type secretData struct {
	Version  int               `json:"v"`
	Sessions map[string]string `json:"sessions"` // 服务器 ID → lemi_session 令牌
	Pins     map[string]string `json:"pins"`     // 服务器地址（scheme://host:port）→ 证书 SHA-256 指纹
}

type secretStore struct {
	path string
	aead cipher.AEAD
	mu   sync.Mutex
	d    secretData
}

// openSecrets 打开（不存在则新建）secrets.db。文件解不开（主密钥换了、文件坏了）时从空开始：
// 远程服务器需要重新登录、自签名证书需要重新确认，不影响本机内核。
func openSecrets(path string, master []byte) (*secretStore, error) {
	k, err := crypt.Derive(master, secretsInfo)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	s := &secretStore{path: path, aead: aead, d: secretData{Version: 1, Sessions: map[string]string{}, Pins: map[string]string{}}}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(path, 0o600)
	}
	if err := s.decode(b); err != nil {
		return s, err // 调用方记日志，照常使用空的 s
	}
	return s, nil
}

var errSecretsCorrupt = errors.New("secrets.db 无法解密（主密钥不匹配或文件已损坏），远程服务器需要重新登录")

func (s *secretStore) decode(b []byte) error {
	ns := s.aead.NonceSize()
	if len(b) < len(secretsMagic)+ns+s.aead.Overhead() || !bytes.HasPrefix(b, []byte(secretsMagic)) {
		return errSecretsCorrupt
	}
	b = b[len(secretsMagic):]
	pt, err := s.aead.Open(nil, b[:ns], b[ns:], []byte(secretsAAD))
	if err != nil {
		return errSecretsCorrupt
	}
	var d secretData
	if err := json.Unmarshal(pt, &d); err != nil {
		return errSecretsCorrupt
	}
	if d.Sessions == nil {
		d.Sessions = map[string]string{}
	}
	if d.Pins == nil {
		d.Pins = map[string]string{}
	}
	s.d = d
	return nil
}

// saveLocked 加密写盘（调用方持有 mu）。
func (s *secretStore) saveLocked() error {
	pt, err := json.Marshal(s.d)
	if err != nil {
		return err
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	out := append([]byte(secretsMagic), nonce...)
	out = s.aead.Seal(out, nonce, pt, []byte(secretsAAD))
	if err := writeFileAtomic(s.path, out, 0o600); err != nil {
		return fmt.Errorf("保存 secrets.db 失败：%w", err)
	}
	return nil
}

func (s *secretStore) session(serverID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d.Sessions[serverID]
}

func (s *secretStore) setSession(serverID, tok string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tok == "" {
		if _, ok := s.d.Sessions[serverID]; !ok {
			return nil
		}
		delete(s.d.Sessions, serverID)
	} else {
		if s.d.Sessions[serverID] == tok {
			return nil
		}
		s.d.Sessions[serverID] = tok
	}
	return s.saveLocked()
}

func (s *secretStore) pin(origin string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d.Pins[origin]
}

func (s *secretStore) setPin(origin, fp string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fp == "" {
		if _, ok := s.d.Pins[origin]; !ok {
			return nil
		}
		delete(s.d.Pins, origin)
	} else {
		s.d.Pins[origin] = fp
	}
	return s.saveLocked()
}
