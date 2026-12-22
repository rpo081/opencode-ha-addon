package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateCAFile(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ssl")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "ca.pem")
	if err := os.WriteFile(inside, []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDir := filepath.Join(base, "other")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outsideDir, "ca.pem")
	if err := os.WriteFile(outside, []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	escape := filepath.Join(root, "escape.pem")
	if err := os.Symlink(outside, escape); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "subdir")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := validateCAFile(inside, root)
	if err != nil || got != inside {
		t.Fatalf("validateCAFile(inside) = %q, %v", got, err)
	}
	for name, path := range map[string]string{
		"relative":     "ssl/ca.pem",
		"outside":      outside,
		"traversal":    root + "/../other/ca.pem",
		"symlink":      escape,
		"directory":    subdir,
		"missing":      filepath.Join(root, "missing.pem"),
		"root itself":  root,
		"prefix trick": root + "x/ca.pem",
	} {
		if _, err := validateCAFile(path, root); err == nil {
			t.Errorf("%s: validateCAFile(%q) unexpectedly succeeded", name, path)
		}
	}
}

func TestReadOptions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "options.json")
	opts, err := readOptions(path)
	if err != nil || opts.CACertificate != "" {
		t.Fatalf("missing options = %+v, %v", opts, err)
	}
	if err := os.WriteFile(path, []byte(`{"ca_certificate":"/ssl/opencode-ca.pem"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err = readOptions(path)
	if err != nil || opts.CACertificate != "/ssl/opencode-ca.pem" {
		t.Fatalf("options = %+v, %v", opts, err)
	}
	if err := os.WriteFile(path, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readOptions(path); err == nil {
		t.Fatal("invalid options JSON was accepted")
	}
}
