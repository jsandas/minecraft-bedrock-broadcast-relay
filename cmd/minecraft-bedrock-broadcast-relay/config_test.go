package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadConfig(t *testing.T) {
	path := writeConfig(t, `
listenAddr: "127.0.0.1:17551"
pingInterval: 3s
ttl: 20s
servers:
  - name: survival
    remoteAddr: "survival.example:7551"
    publicIp: "192.0.2.10"
  - name: creative
    remoteAddr: "creative.example:7551"
`)

	cfg, err := loadConfig(path, configOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NNListenAddr != "127.0.0.1:17551" || cfg.PingInterval != 3*time.Second || cfg.NNTTL != 20*time.Second {
		t.Fatalf("unexpected global config: %+v", cfg)
	}
	if len(cfg.Servers) != 2 || cfg.Servers[1].Name != "creative" {
		t.Fatalf("unexpected servers: %+v", cfg.Servers)
	}
}

func TestLoadConfigAppliesExplicitOverrides(t *testing.T) {
	path := writeConfig(t, `
listenAddr: "127.0.0.1:17551"
pingInterval: 3s
ttl: 20s
servers:
  - name: survival
    remoteAddr: "survival.example:7551"
`)

	cfg, err := loadConfig(path, configOverrides{
		listenAddr:   "0.0.0.0:27551",
		pingInterval: 7 * time.Second,
		ttl:          30 * time.Second,
		listenSet:    true,
		pingSet:      true,
		ttlSet:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NNListenAddr != "0.0.0.0:27551" || cfg.PingInterval != 7*time.Second || cfg.NNTTL != 30*time.Second {
		t.Fatalf("overrides not applied: %+v", cfg)
	}
}

func TestLoadConfigRejectsInvalidServers(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
	}{
		{
			name: "empty",
			yaml: "servers: []\n",
		},
		{
			name: "duplicate name",
			yaml: `
servers:
  - name: same
    remoteAddr: "one.example:7551"
  - name: same
    remoteAddr: "two.example:7551"
`,
		},
		{
			name: "duplicate endpoint",
			yaml: `
servers:
  - name: one
    remoteAddr: "same.example:7551"
  - name: two
    remoteAddr: "same.example:7551"
`,
		},
		{
			name: "invalid public IP",
			yaml: `
servers:
  - name: one
    remoteAddr: "one.example:7551"
    publicIp: "not-an-ip"
`,
		},
		{
			name: "unknown field",
			yaml: `
unknown: true
servers:
  - name: one
    remoteAddr: "one.example:7551"
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadConfig(writeConfig(t, tc.yaml), configOverrides{}); err == nil {
				t.Fatal("expected configuration error")
			}
		})
	}
}

func writeConfig(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "relay.yaml")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
