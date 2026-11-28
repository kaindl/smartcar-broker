package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDeployment(t *testing.T) {
	tests := []struct {
		name, data string
		valid      bool
	}{
		{"empty mapping", "{}", true},
		{"typed fields", "webhook: {port: 080, addresses: ['::1'], trusted_terminator: true}\noperator: {group_id: 0}", true},
		{"empty", "", false},
		{"unknown key", "operator: {SECRET_SENTINEL: x}", false},
		{"duplicate", "operator: {group_id: 1, group_id: 2}", false},
		{"null", "operator: {socket_path: null}", false},
		{"quoted integer", "webhook: {port: '80'}", false},
		{"hex integer", "webhook: {port: 0x50}", false},
		{"overflow", "webhook: {port: 999999999999999999999999}", false},
		{"wrong boolean", "webhook: {trusted_terminator: TRUE}", false},
		{"alias", "operator: &x {group_id: 1}\ndatabase: *x", false},
		{"tag", "database: {path: !!str secret}", false},
		{"multiple", "{}\n---\n{}", false},
		{"size", strings.Repeat(" ", maxConfigSize+1), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tt.data), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadDeployment(path)
			if (err == nil) != tt.valid {
				t.Fatalf("LoadDeployment: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "SECRET_SENTINEL") {
				t.Fatal("error disclosed unknown key")
			}
			if tt.name == "typed fields" && cfg.Webhook.Port != 80 {
				t.Fatalf("decimal port = %d, want 80", cfg.Webhook.Port)
			}
		})
	}
}
