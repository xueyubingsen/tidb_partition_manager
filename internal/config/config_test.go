package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, extra string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "manager.conf")
	raw := "metadata.defaults_file=/tmp/meta.cnf\n" +
		"metadata.database=partition_manager\n" +
		"target.defaults_file=/tmp/target.cnf\n" + extra
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPartitionInitializationDefaults(t *testing.T) {
	cfg, err := Load(writeConfig(t, "security.sm4_key_file=/secure/sm4.key\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Partition.InitBatchSize != 128 || cfg.Partition.MaxInitPartitions != 2048 {
		t.Fatalf("unexpected defaults: %+v", cfg.Partition)
	}
	if cfg.Metadata.SM4KeyFile != "/secure/sm4.key" || cfg.Target.SM4KeyFile != "/secure/sm4.key" {
		t.Fatalf("SM4 key was not propagated: meta=%q target=%q", cfg.Metadata.SM4KeyFile, cfg.Target.SM4KeyFile)
	}
}

func TestPartitionInitializationLimits(t *testing.T) {
	_, err := Load(writeConfig(t, "partition.init_batch_size=100\npartition.max_init_partitions=99\n"))
	if err == nil || !strings.Contains(err.Error(), "init_batch_size") {
		t.Fatalf("expected limit validation error, got %v", err)
	}
	_, err = Load(writeConfig(t, "partition.init_batch_size=128\npartition.max_init_partitions=8191\n"))
	if err == nil || !strings.Contains(err.Error(), "8190") {
		t.Fatalf("expected TiDB partition limit error, got %v", err)
	}
}
