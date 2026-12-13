package mysqlcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tidb-partition-manager/internal/config"
	"tidb-partition-manager/internal/sm4crypto"
)

func TestPrepareEncryptedDefaultsFile(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "sm4.key")
	if err := sm4crypto.GenerateKeyFile(keyFile, false); err != nil {
		t.Fatal(err)
	}
	password := `p@ss #; \\ "word"`
	encrypted, err := sm4crypto.EncryptString(password, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	defaults := filepath.Join(dir, "meta.conf")
	if err := os.WriteFile(defaults, []byte("[client]\nuser=test\npassword="+encrypted+"\nssl-mode=DISABLED\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtimeFile, cleanup, err := prepareDefaultsFile(config.DB{DefaultsFile: defaults, SM4KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	if runtimeFile == defaults {
		t.Fatal("encrypted password should use a temporary defaults file")
	}
	info, err := os.Stat(runtimeFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("temporary mode=%04o", info.Mode().Perm())
	}
	raw, err := os.ReadFile(runtimeFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, encrypted) || !strings.Contains(text, `password="p@ss #; \\\\ \"word\""`) {
		t.Fatalf("unexpected temporary defaults file: %q", text)
	}
	cleanup()
	if _, err := os.Stat(runtimeFile); !os.IsNotExist(err) {
		t.Fatalf("temporary defaults file was not removed: %v", err)
	}
}

func TestClientRunDecryptsOnlyForMysqlProcessAndRemovesTempFile(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "sm4.key")
	if err := sm4crypto.GenerateKeyFile(keyFile, false); err != nil {
		t.Fatal(err)
	}
	encrypted, err := sm4crypto.EncryptString("secret-password", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	defaults := filepath.Join(dir, "target.conf")
	if err := os.WriteFile(defaults, []byte("[client]\npassword="+encrypted+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(dir, "capture")
	fakeMysql := filepath.Join(dir, "mysql")
	script := `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    --defaults-extra-file=*)
      file=${arg#*=}
      printf '%s' "$file" > "$CAPTURE_PATH.path"
      cp "$file" "$CAPTURE_PATH.content"
      ;;
  esac
done
printf 'OK'
`
	if err := os.WriteFile(fakeMysql, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CAPTURE_PATH", capture)
	client := Client{DB: config.DB{DefaultsFile: defaults, SM4KeyFile: keyFile}}
	out, err := client.Run(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	if out != "OK" {
		t.Fatalf("out=%q", out)
	}
	runtimePath, err := os.ReadFile(capture + ".path")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(string(runtimePath)); !os.IsNotExist(err) {
		t.Fatalf("runtime defaults file still exists: %v", err)
	}
	runtimeContent, err := os.ReadFile(capture + ".content")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runtimeContent), `password="secret-password"`) || strings.Contains(string(runtimeContent), encrypted) {
		t.Fatalf("unexpected runtime defaults: %q", runtimeContent)
	}
}

func TestPreparePlainDefaultsFileUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain.conf")
	if err := os.WriteFile(path, []byte("[client]\npassword=plain\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, cleanup, err := prepareDefaultsFile(config.DB{DefaultsFile: path})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if got != path {
		t.Fatalf("plain defaults path changed: %s", got)
	}
}
