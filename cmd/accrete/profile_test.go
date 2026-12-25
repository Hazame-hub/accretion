package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileRenderAndCheck(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "p.yaml")
	if err := os.WriteFile(f, []byte(`apiVersion: accretion/v1alpha1
kind: SystemProfile
metadata: {name: web}
spec:
  timezone: Europe/Paris
  packages: {all: [nginx]}
  ssh: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"profile", "check", "-f", f}, nil, &out, &errb, os.Getenv); code != 0 {
		t.Fatalf("check exit %d: %s", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := run(context.Background(), []string{"profile", "render", "-f", f, "--target", "kickstart"}, nil, &out, &errb, os.Getenv); code != 0 {
		t.Fatalf("render exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "\nnginx\n") || !strings.Contains(errb.String(), "note: ") {
		t.Errorf("kickstart %q, notes %q", out.String(), errb.String())
	}
	o := filepath.Join(dir, "out")
	if code := run(context.Background(), []string{"profile", "render", "-f", f, "--target", "autoinstall", "-o", o}, nil, &out, &errb, os.Getenv); code != 0 {
		t.Fatalf("render -o exit %d: %s", code, errb.String())
	}
	for _, n := range []string{"user-data", "meta-data", "accrete-post.sh"} {
		if _, err := os.Stat(filepath.Join(o, n)); err != nil {
			t.Error(err)
		}
	}
	if code := run(context.Background(), []string{"profile", "render", "-f", f, "--target", "cloud-init"}, nil, &out, &errb, os.Getenv); code != 1 {
		t.Errorf("cloud-init without a family: exit %d", code)
	}
}
