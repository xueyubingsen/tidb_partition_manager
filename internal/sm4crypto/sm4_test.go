package sm4crypto

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSM4OfficialVector(t *testing.T) {
	key, _ := hex.DecodeString("0123456789abcdeffedcba9876543210")
	plain, _ := hex.DecodeString("0123456789abcdeffedcba9876543210")
	want := "681edf34d206965e86b3e94f536e4246"
	block, err := newCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := make([]byte, 16)
	block.Encrypt(ciphertext, plain)
	if got := hex.EncodeToString(ciphertext); got != want {
		t.Fatalf("ciphertext=%s want=%s", got, want)
	}
	decrypted := make([]byte, 16)
	block.Decrypt(decrypted, ciphertext)
	if hex.EncodeToString(decrypted) != hex.EncodeToString(plain) {
		t.Fatal("decrypt mismatch")
	}
}

func TestKeyFileEncryptDecryptAndTamperDetection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sm4.key")
	if err := GenerateKeyFile(path, false); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%04o", info.Mode().Perm())
	}
	if err := GenerateKeyFile(path, false); err == nil || !strings.Contains(err.Error(), "拒绝覆盖") {
		t.Fatalf("expected overwrite refusal, got %v", err)
	}
	encrypted, err := EncryptString(`p@ss w\\"ord`, path)
	if err != nil {
		t.Fatal(err)
	}
	if !IsEncrypted(encrypted) {
		t.Fatalf("not encrypted marker: %s", encrypted)
	}
	plain, err := DecryptString(encrypted, path)
	if err != nil {
		t.Fatal(err)
	}
	if plain != `p@ss w\\"ord` {
		t.Fatalf("plain=%q", plain)
	}
	tampered := encrypted[:len(encrypted)-3] + "AA)"
	if _, err := DecryptString(tampered, path); err == nil {
		t.Fatal("tampered ciphertext should fail")
	}
}

func TestRejectLooseKeyPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sm4.key")
	if err := GenerateKeyFile(path, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKeyFile(path); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("expected permission error, got %v", err)
	}
}
