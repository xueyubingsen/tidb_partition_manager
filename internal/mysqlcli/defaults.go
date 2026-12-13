package mysqlcli

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"tidb-partition-manager/internal/config"
	"tidb-partition-manager/internal/sm4crypto"
)

var passwordOption = regexp.MustCompile(`(?m)^([ \t]*password[ \t]*=[ \t]*)([^\r\n]*)(\r?)$`)

func prepareDefaultsFile(db config.DB) (string, func(), error) {
	raw, err := os.ReadFile(db.DefaultsFile)
	if err != nil {
		return "", func() {}, fmt.Errorf("读取MySQL defaults-file失败: %w", err)
	}
	matches := passwordOption.FindAllSubmatchIndex(raw, -1)
	if len(matches) == 0 {
		return db.DefaultsFile, func() {}, nil
	}

	updated := append([]byte(nil), raw...)
	changed := false
	for i := len(matches) - 1; i >= 0; i-- {
		m := matches[i]
		value := strings.TrimSpace(string(raw[m[4]:m[5]]))
		if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
			value = value[1 : len(value)-1]
		}
		if !sm4crypto.IsEncrypted(value) {
			continue
		}
		plaintext, err := sm4crypto.DecryptString(value, db.SM4KeyFile)
		if err != nil {
			return "", func() {}, fmt.Errorf("解密MySQL defaults-file密码失败: %w", err)
		}
		encoded, err := quoteOptionValue(plaintext)
		if err != nil {
			return "", func() {}, err
		}
		next := make([]byte, 0, len(updated)+len(encoded)-(m[5]-m[4]))
		next = append(next, updated[:m[4]]...)
		next = append(next, encoded...)
		next = append(next, updated[m[5]:]...)
		updated = next
		changed = true
	}
	if !changed {
		return db.DefaultsFile, func() {}, nil
	}

	f, err := os.CreateTemp("", ".tidb-pm-defaults-*.cnf")
	if err != nil {
		return "", func() {}, fmt.Errorf("创建临时defaults-file失败: %w", err)
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return "", func() {}, fmt.Errorf("设置临时defaults-file权限失败: %w", err)
	}
	if _, err := f.Write(updated); err != nil {
		_ = f.Close()
		cleanup()
		return "", func() {}, fmt.Errorf("写入临时defaults-file失败: %w", err)
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("关闭临时defaults-file失败: %w", err)
	}
	return path, cleanup, nil
}

func quoteOptionValue(value string) (string, error) {
	if strings.ContainsAny(value, "\r\n\x00") {
		return "", fmt.Errorf("MySQL密码不能包含换行或NUL字符")
	}
	escaped := strings.ReplaceAll(value, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`, nil
}
