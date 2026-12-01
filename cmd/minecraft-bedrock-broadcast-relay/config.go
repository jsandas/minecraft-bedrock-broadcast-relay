package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	defaultListenAddr   = "0.0.0.0:7551"
	defaultPingInterval = 5 * time.Second
	defaultNNTTL        = 15 * time.Second
)

// ServerConfig identifies one Minecraft server represented by the relay.
type ServerConfig struct {
	Name       string `yaml:"name"`
	RemoteAddr string `yaml:"remoteAddr"`
	PublicIP   string `yaml:"publicIp"`
}

// Config holds relay-wide settings and the Minecraft servers to represent.
type Config struct {
	NNListenAddr string
	PingInterval time.Duration
	NNTTL        time.Duration
	Servers      []ServerConfig
}

type fileConfig struct {
	ListenAddr   string         `yaml:"listenAddr"`
	PingInterval string         `yaml:"pingInterval"`
	TTL          string         `yaml:"ttl"`
	Servers      []ServerConfig `yaml:"servers"`
}

type configOverrides struct {
	listenAddr   string
	pingInterval time.Duration
	ttl          time.Duration
	listenSet    bool
	pingSet      bool
	ttlSet       bool
}

func loadConfig(path string, overrides configOverrides) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open config %q: %w", path, err)
	}
	defer f.Close()

	var raw fileConfig
	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)
	if err = decoder.Decode(&raw); err != nil {
		return Config{}, fmt.Errorf("decode config %q: %w", path, err)
	}
	var extra any
	err = decoder.Decode(&extra)
	if !errors.Is(err, io.EOF) {
		if err == nil {
			return Config{}, fmt.Errorf("decode config %q: multiple YAML documents are not supported", path)
		}
		return Config{}, fmt.Errorf("decode config %q: %w", path, err)
	}

	cfg := Config{
		NNListenAddr: defaultListenAddr,
		PingInterval: defaultPingInterval,
		NNTTL:        defaultNNTTL,
		Servers:      raw.Servers,
	}
	normalizeServerNames(cfg.Servers)
	if raw.ListenAddr != "" {
		cfg.NNListenAddr = raw.ListenAddr
	}
	if raw.PingInterval != "" {
		cfg.PingInterval, err = time.ParseDuration(raw.PingInterval)
		if err != nil {
			return Config{}, fmt.Errorf("invalid pingInterval %q: %w", raw.PingInterval, err)
		}
	}
	if raw.TTL != "" {
		cfg.NNTTL, err = time.ParseDuration(raw.TTL)
		if err != nil {
			return Config{}, fmt.Errorf("invalid ttl %q: %w", raw.TTL, err)
		}
	}

	if overrides.listenSet {
		cfg.NNListenAddr = overrides.listenAddr
	}
	if overrides.pingSet {
		cfg.PingInterval = overrides.pingInterval
	}
	if overrides.ttlSet {
		cfg.NNTTL = overrides.ttl
	}

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func legacyConfig(remoteAddr, listenAddr, publicIP string, pingInterval, ttl time.Duration) Config {
	return Config{
		NNListenAddr: listenAddr,
		PingInterval: pingInterval,
		NNTTL:        ttl,
		Servers: []ServerConfig{{
			Name:       "default",
			RemoteAddr: remoteAddr,
			PublicIP:   publicIP,
		}},
	}
}

func (c Config) validate() error {
	if err := validateUDPAddr("listenAddr", c.NNListenAddr); err != nil {
		return err
	}
	if c.PingInterval <= 0 {
		return errors.New("pingInterval must be greater than zero")
	}
	if c.NNTTL <= 0 {
		return errors.New("ttl must be greater than zero")
	}
	if len(c.Servers) == 0 {
		return errors.New("config must define at least one server")
	}

	names := make(map[string]struct{}, len(c.Servers))
	remotes := make(map[string]struct{}, len(c.Servers))
	for i, server := range c.Servers {
		prefix := fmt.Sprintf("servers[%d]", i)
		if server.Name == "" {
			return fmt.Errorf("%s.name is required", prefix)
		}
		if _, exists := names[server.Name]; exists {
			return fmt.Errorf("duplicate server name %q", server.Name)
		}
		names[server.Name] = struct{}{}

		if err := validateUDPAddr(prefix+".remoteAddr", server.RemoteAddr); err != nil {
			return err
		}
		if _, exists := remotes[server.RemoteAddr]; exists {
			return fmt.Errorf("duplicate server remoteAddr %q", server.RemoteAddr)
		}
		remotes[server.RemoteAddr] = struct{}{}

		if server.PublicIP != "" && net.ParseIP(server.PublicIP) == nil {
			return fmt.Errorf("%s.publicIp must be an IPv4 or IPv6 address", prefix)
		}
	}
	return nil
}

func validateUDPAddr(field, addr string) error {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s %q must be host:port: %w", field, addr, err)
	}
	if host == "" {
		return fmt.Errorf("%s %q must include a host", field, addr)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%s %q has invalid port", field, addr)
	}
	return nil
}

func normalizeServerNames(servers []ServerConfig) {
	for i := range servers {
		servers[i].Name = strings.TrimSpace(servers[i].Name)
		servers[i].RemoteAddr = strings.TrimSpace(servers[i].RemoteAddr)
		servers[i].PublicIP = strings.TrimSpace(servers[i].PublicIP)
	}
}
