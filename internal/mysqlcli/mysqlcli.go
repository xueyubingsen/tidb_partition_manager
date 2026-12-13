package mysqlcli

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"tidb-partition-manager/internal/config"
)

type Client struct {
	DB config.DB
}

func (c Client) args(batch bool) []string {
	args := []string{"--defaults-extra-file=" + c.DB.DefaultsFile, "--connect-timeout=10", "--default-character-set=utf8mb4"}
	if c.DB.Host != "" {
		args = append(args, "-h", c.DB.Host)
	}
	if c.DB.Port != 0 {
		args = append(args, "-P", fmt.Sprint(c.DB.Port))
	}
	if c.DB.User != "" {
		args = append(args, "-u", c.DB.User)
	}
	if batch {
		args = append(args, "--batch", "--raw", "--skip-column-names")
	}
	if c.DB.Database != "" {
		args = append(args, c.DB.Database)
	}
	return args
}

func (c Client) Run(ctx context.Context, sql string) (string, error) {
	defaultsFile, cleanup, err := prepareDefaultsFile(c.DB)
	if err != nil {
		return "", err
	}
	defer cleanup()
	runtimeClient := c
	runtimeClient.DB.DefaultsFile = defaultsFile
	cmd := exec.CommandContext(ctx, "mysql", runtimeClient.args(true)...)
	cmd.Stdin = strings.NewReader(sql)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("mysql执行失败: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func (c Client) Exec(ctx context.Context, sql string) error {
	_, err := c.Run(ctx, sql)
	return err
}

func Rows(raw string) [][]string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	rows := make([][]string, 0, len(lines))
	for _, line := range lines {
		rows = append(rows, strings.Split(line, "\t"))
	}
	return rows
}

func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func Ident(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}
