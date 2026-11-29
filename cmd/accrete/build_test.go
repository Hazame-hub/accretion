package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildRunsTheRecipeAndWritesItsRecord(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	podman := `#!/usr/bin/env bash
case "$1" in
  save) echo oci > "$5" ;;
  image) echo "sha256:` + strings.Repeat("1", 64) + `" ;;
  --version) echo "podman version 5.4.0" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(podman), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("ACCRETE_BUILD_ROOT", filepath.Join(dir, "root"))
	recipe := filepath.Join(dir, "image.yaml")
	if err := os.WriteFile(recipe, []byte(`apiVersion: accretion/v1alpha1
kind: ImageBuild
metadata: {name: tools}
spec:
  format: oci
  source: {image: "docker.io/library/alpine:3.21"}
  container: {tag: "lab/tools:1", builder: podman, packages: [curl]}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	var stdout, stderr bytes.Buffer
	if code := runBuild(context.Background(), []string{"-f", recipe, "--out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout.String(), stderr.String())
	}
	raw, err := os.ReadFile(filepath.Join(out, "tools.build.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rec buildRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Result.Artifact != filepath.Join(out, "tools.tar") || rec.Result.Recipe != rec.Recipe.Digest() || rec.Result.ImageID == "" {
		t.Errorf("record: %+v", rec.Result)
	}
	if !strings.Contains(stdout.String(), "Built tools: "+filepath.Join(out, "tools.tar")) {
		t.Errorf("stdout:\n%s", stdout.String())
	}

	stdout.Reset()
	if code := runBuild(context.Background(), []string{"-f", recipe, "--script"}, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "#!/usr/bin/env bash") {
		t.Errorf("--script: exit %d\n%s", code, stdout.String())
	}
	bad := filepath.Join(dir, "bad.yaml")
	_ = os.WriteFile(bad, []byte("apiVersion: accretion/v1alpha1\nkind: ImageBuild\nmetadata: {name: x}\nspec: {format: iso, source: {url: 'https://x.example/a.iso'}, iso: {kickstart: text}}\n"), 0o644)
	stderr.Reset()
	if code := runBuild(context.Background(), []string{"-f", bad}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "sha256") {
		t.Errorf("an unpinned source: exit %d\n%s", code, stderr.String())
	}
}
