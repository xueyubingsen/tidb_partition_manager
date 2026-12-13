package sm4crypto

import (
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	keyPrefix    = "SM4_KEY_V1:"
	cipherPrefix = "ENC(SM4GCM:v1:"
	aad          = "tidb-partition-manager/defaults-password/v1"
)

func GenerateKeyFile(path string, force bool) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("密钥文件路径不能为空")
	}
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	content := []byte(keyPrefix + base64.StdEncoding.EncodeToString(key) + "\n")
	if force {
		// Write-then-rename avoids following an existing symlink and prevents a
		// partially written key from replacing the previous usable key.
		dir := filepath.Dir(path)
		f, err := os.CreateTemp(dir, ".sm4-key-*")
		if err != nil {
			return err
		}
		tmp := f.Name()
		cleanup := func() { _ = os.Remove(tmp) }
		if err := f.Chmod(0o600); err != nil {
			_ = f.Close()
			cleanup()
			return err
		}
		if _, err := f.Write(content); err != nil {
			_ = f.Close()
			cleanup()
			return err
		}
		if err := f.Close(); err != nil {
			cleanup()
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			cleanup()
			return err
		}
		return os.Chmod(path, 0o600)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("密钥文件已存在，拒绝覆盖；确认后使用--force: %s", path)
		}
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func EncryptString(plaintext, keyFile string) (string, error) {
	if plaintext == "" {
		return "", fmt.Errorf("密码不能为空")
	}
	if strings.ContainsAny(plaintext, "\r\n\x00") {
		return "", fmt.Errorf("密码不能包含换行或NUL字符")
	}
	key, err := LoadKeyFile(keyFile)
	if err != nil {
		return "", err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), []byte(aad))
	payload := append(nonce, sealed...)
	return cipherPrefix + base64.StdEncoding.EncodeToString(payload) + ")", nil
}

func DecryptString(value, keyFile string) (string, error) {
	if !IsEncrypted(value) {
		return "", fmt.Errorf("密码不是受支持的SM4-GCM密文")
	}
	encoded := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(value), cipherPrefix), ")")
	payload, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("SM4-GCM密文Base64无效")
	}
	key, err := LoadKeyFile(keyFile)
	if err != nil {
		return "", err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	if len(payload) < gcm.NonceSize()+gcm.Overhead() {
		return "", fmt.Errorf("SM4-GCM密文长度无效")
	}
	plaintext, err := gcm.Open(nil, payload[:gcm.NonceSize()], payload[gcm.NonceSize():], []byte(aad))
	if err != nil {
		return "", fmt.Errorf("SM4-GCM解密失败：密钥错误或密文已损坏")
	}
	return string(plaintext), nil
}

func IsEncrypted(value string) bool {
	v := strings.TrimSpace(value)
	return strings.HasPrefix(v, cipherPrefix) && strings.HasSuffix(v, ")")
}

func LoadKeyFile(path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("未配置SM4密钥文件；请设置security.sm4_key_file")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("读取SM4密钥文件失败: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("SM4密钥文件权限必须为0600: %s 当前=%04o", path, info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取SM4密钥文件失败: %w", err)
	}
	text := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(text, keyPrefix) {
		return nil, fmt.Errorf("SM4密钥文件格式无效")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(text, keyPrefix))
	if err != nil || len(key) != 16 {
		return nil, fmt.Errorf("SM4密钥文件内容无效")
	}
	return key, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := newCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
