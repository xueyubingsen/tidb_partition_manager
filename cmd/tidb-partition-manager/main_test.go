package main

import (
	"reflect"
	"testing"
)

func TestFlagsFirstAllowsTableBeforeFlags(t *testing.T) {
	in := []string{"test.cdsp_input_log", "--as-of", "2026-09-01", "--dry-run", "--config", "./manager.conf"}
	want := []string{"--as-of", "2026-09-01", "--dry-run", "--config", "./manager.conf", "test.cdsp_input_log"}
	got := flagsFirst(in, map[string]bool{"dry-run": true})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestFlagsFirstKeepsFlagsBeforeTable(t *testing.T) {
	in := []string{"--as-of=2026-09-01", "--dry-run", "--config", "./manager.conf", "test.cdsp_input_log"}
	want := append([]string(nil), in...)
	got := flagsFirst(in, map[string]bool{"dry-run": true})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}
