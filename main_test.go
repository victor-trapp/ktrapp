package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/victor-trapp/ktrapp/internal/config"
)

const token = "ktrapp@pve!lab=11111111-aaaa-4aaa-8aaa-111111111111"

func withConfig(t *testing.T, body string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".ktrapp")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{"config": body, "proxmox-token": token} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(config.EnvPath, filepath.Join(dir, "config"))
}

// "ktrapp pods --readonly" must not start a session that can delete things.
func TestStrayArgumentsAreRefused(t *testing.T) {
	for _, args := range [][]string{{"pods"}, {"pods", "--readonly"}, {"--demo", "x"}, {"--readonyl"}} {
		if err := newFlags().parse(args); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
	if err := run([]string{"config", "init", token}); err == nil || strings.Contains(err.Error(), "11111111") {
		t.Errorf("err = %v, want a refusal that does not repeat the token", err)
	}
}

func TestFlagsBeatTheConfigFile(t *testing.T) {
	withConfig(t, "readonly: true\nview: pods\nprotect: live\n")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := newFlags()
	if err := f.parse([]string{"--view=nodes"}); err != nil {
		t.Fatal(err)
	}
	if err := f.fill(cfg); err != nil {
		t.Fatal(err)
	}
	if !*f.readOnly || *f.view != "nodes" || *f.protect != "live" {
		t.Errorf("readonly %v, view %s, protect %s", *f.readOnly, *f.view, *f.protect)
	}
}

func TestBadValueInConfigNamesTheSetting(t *testing.T) {
	withConfig(t, "interval: soon")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := newFlags().fill(cfg); err == nil || !strings.Contains(err.Error(), "interval") {
		t.Errorf("err = %v", err)
	}
}

func TestConfigViewHidesTheToken(t *testing.T) {
	withConfig(t, "readonly: true\nproxmox: {endpoint: 'https://pve:8006'}")
	var out bytes.Buffer
	if err := viewConfig(&out, newFlags(), config.Env{}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "11111111") {
		t.Errorf("the token is in the output:\n%s", got)
	}
	for _, want := range []string{"ktrapp@pve!lab=<hidden>", "https://pve:8006", "proxmox-token"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}
