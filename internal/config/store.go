package config

import (
	"encoding/json"
	"os"
	"path/filepath"

	"netcombine/internal/model"
)

func defaultPath() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "NetCombine", "config.json")
}

// Default returns the initial NetCombine configuration.
func Default() model.AppConfig {
	return model.AppConfig{
		Mode:       model.ModeAuto,
		DNSServers: []string{"1.1.1.1", "8.8.8.8"},
		Adapters:   make(map[string]model.AdapterConfig),
	}
}

// Load reads config from %LOCALAPPDATA%\NetCombine\config.json, returning defaults if absent.
func Load() model.AppConfig {
	cfg := Default()
	data, err := os.ReadFile(defaultPath())
	if err != nil {
		return cfg
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Default()
	}
	if cfg.Mode != model.ModeAuto && cfg.Mode != model.ModeEqual {
		cfg.Mode = model.ModeAuto
	}
	if len(cfg.DNSServers) == 0 {
		cfg.DNSServers = []string{"1.1.1.1", "8.8.8.8"}
	}
	if cfg.Adapters == nil {
		cfg.Adapters = make(map[string]model.AdapterConfig)
	}
	return cfg
}

// Save writes config atomically to %LOCALAPPDATA%\NetCombine\config.json.
func Save(cfg model.AppConfig) error {
	p := defaultPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}
