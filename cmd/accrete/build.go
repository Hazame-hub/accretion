package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/hazame-hub/accretion/imagebuild"
)

// accrete build: build a custom image from an ImageBuild recipe on this
// machine. The recipe is rendered into one bash script (package imagebuild),
// the same script Sybil runs on a builder machine.

const buildUsage = `Usage:
  accrete build -f image.yaml [--out DIR] [--script]

Builds the image an ImageBuild recipe (apiVersion accretion/v1alpha1)
declares, on this machine:

  format: iso    a RHEL-family installer with a kickstart embedded, so it
                 installs unattended when it boots (needs mkksiso from lorax
                 and xorriso; run as root on RHEL/Rocky/Alma 9.2+ or Fedora)
  format: qcow2  a cloud image customised offline: packages, files, commands
                 (needs virt-customize and virt-sysprep from guestfs-tools,
                 and qemu-img)
  format: oci    a container image from a base image and a generated
                 Containerfile (needs podman, buildah or docker)

The source is downloaded (or read from spec.source.path) and refused unless
its SHA-256 is the recipe's. The artifact, the kickstart or Containerfile it
was built with, and NAME.build.json (its SHA-256, size, the recipe digest and
the tools' versions) land in --out (default
/var/tmp/accrete-build/NAME-DIGEST/out). Downloads are cached in
$ACCRETE_BUILD_ROOT/cache (default /var/tmp/accrete-build/cache).

--script prints the build script instead of running it.

Exit status: 0 built, 1 the build failed, 2 the recipe is not valid,
3 a tool the build needs is not installed (each one is named).
`

// buildRecord is NAME.build.json.
type buildRecord struct {
	Recipe     imagebuild.Recipe `json:"recipe"`
	Result     imagebuild.Result `json:"result"`
	StartedAt  time.Time         `json:"started_at"`
	FinishedAt time.Time         `json:"finished_at"`
}

func runBuild(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("accrete build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, buildUsage) }
	file := fs.String("f", "", "the ImageBuild recipe")
	out := fs.String("out", "", "the directory the artifact is written to")
	onlyScript := fs.Bool("script", false, "print the build script and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *file == "" || fs.NArg() > 0 {
		_, _ = fmt.Fprint(stderr, buildUsage)
		return 2
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accrete: %v\n", err)
		return 2
	}
	recipe, err := imagebuild.Parse(data)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accrete: %s: %v\n", *file, err)
		return 2
	}
	script, err := imagebuild.Script(recipe)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accrete: %s: %v\n", *file, err)
		return 2
	}
	if *onlyScript {
		_, _ = io.WriteString(stdout, script)
		return 0
	}
	env := os.Environ()
	if *out != "" {
		abs, err := filepath.Abs(*out)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "accrete: --out: %v\n", err)
			return 2
		}
		env = append(env, "ACCRETE_BUILD_OUT="+abs)
	}
	started := time.Now().UTC()
	var captured bytes.Buffer
	cmd := exec.CommandContext(ctx, "bash", "-s")
	cmd.Stdin = bytes.NewReader([]byte(script))
	cmd.Stdout = io.MultiWriter(stdout, &captured)
	cmd.Stderr = stderr
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == imagebuild.ExitMissingTools {
			return 3
		}
		_, _ = fmt.Fprintf(stderr, "accrete: the build of %s failed: %v\n", recipe.Metadata.Name, err)
		return 1
	}
	res, err := imagebuild.ParseResult(captured.String(), recipe.Digest())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accrete: %v\n", err)
		return 1
	}
	rec, _ := json.MarshalIndent(buildRecord{Recipe: recipe, Result: res, StartedAt: started, FinishedAt: time.Now().UTC()}, "", "  ")
	recFile := filepath.Join(filepath.Dir(res.Artifact), recipe.Metadata.Name+".build.json")
	if err := os.WriteFile(recFile, append(rec, '\n'), 0o644); err != nil {
		_, _ = fmt.Fprintf(stderr, "accrete: built, but could not write %s: %v\n", recFile, err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "Built %s: %s\n  sha256 %s, %d bytes\n  record %s\n", recipe.Metadata.Name, res.Artifact, res.SHA256, res.Size, recFile)
	return 0
}
