package main

import (
	"path/filepath"
	"testing"
)

func TestConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PA_CONFIG_DIR", "")
	if got, err := configDir(); err != nil || got != filepath.Join(home, ".config", "personal-agent") {
		t.Fatal(got, err)
	}
	t.Setenv("PA_CONFIG_DIR", "relative")
	if _, err := configDir(); err == nil {
		t.Fatal("accepted relative path")
	}
	t.Setenv("PA_CONFIG_DIR", home)
	if got, err := configDir(); err != nil || got != home {
		t.Fatal(got, err)
	}
}

func TestInvalidCloudMode(t *testing.T) {
	t.Setenv("PA_CLOUD", "ser ve")
	if err := run(); err == nil {
		t.Fatal("accepted unknown cloud mode")
	}
}
