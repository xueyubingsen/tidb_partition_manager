package config

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type DB struct {
	DefaultsFile string
	SM4KeyFile   string
	Host         string
	Port         int
	Database     string
	User         string
}

type Config struct {
	Metadata  DB
	Target    DB
	LogLevel  string
	Partition struct {
		InitBatchSize     int
		MaxInitPartitions int
	}
}

func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()

	values := map[string]string{}
	s := bufio.NewScanner(f)
	for lineNo := 1; s.Scan(); lineNo++ {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return Config{}, fmt.Errorf("%s:%d: 配置必须是 key=value", path, lineNo)
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	if err := s.Err(); err != nil {
		return Config{}, err
	}

	port := func(key string, fallback int) (int, error) {
		v := values[key]
		if v == "" {
			return fallback, nil
		}
		return strconv.Atoi(v)
	}
	metadataPort, err := port("metadata.port", 4000)
	if err != nil {
		return Config{}, fmt.Errorf("metadata.port: %w", err)
	}
	targetPort, err := port("target.port", 4000)
	if err != nil {
		return Config{}, fmt.Errorf("target.port: %w", err)
	}

	sm4KeyFile := values["security.sm4_key_file"]
	cfg := Config{
		Metadata: DB{DefaultsFile: values["metadata.defaults_file"], SM4KeyFile: sm4KeyFile, Host: values["metadata.host"], Port: metadataPort, Database: values["metadata.database"], User: values["metadata.user"]},
		Target:   DB{DefaultsFile: values["target.defaults_file"], SM4KeyFile: sm4KeyFile, Host: values["target.host"], Port: targetPort, Database: values["target.database"], User: values["target.user"]},
		LogLevel: values["log.level"],
	}
	initBatchSize, err := port("partition.init_batch_size", 128)
	if err != nil {
		return Config{}, fmt.Errorf("partition.init_batch_size: %w", err)
	}
	maxInitPartitions, err := port("partition.max_init_partitions", 2048)
	if err != nil {
		return Config{}, fmt.Errorf("partition.max_init_partitions: %w", err)
	}
	if initBatchSize < 1 || maxInitPartitions < 1 || initBatchSize > maxInitPartitions || maxInitPartitions > 8190 {
		return Config{}, fmt.Errorf("要求 1 <= partition.init_batch_size <= partition.max_init_partitions <= 8190")
	}
	cfg.Partition.InitBatchSize = initBatchSize
	cfg.Partition.MaxInitPartitions = maxInitPartitions
	if cfg.Metadata.Database == "" {
		return Config{}, fmt.Errorf("缺少 metadata.database")
	}
	if cfg.Metadata.DefaultsFile == "" || cfg.Target.DefaultsFile == "" {
		return Config{}, fmt.Errorf("metadata.defaults_file 和 target.defaults_file 必填")
	}
	return cfg, nil
}
