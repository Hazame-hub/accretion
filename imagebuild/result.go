package imagebuild

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Result is what a build reports on its result line.
type Result struct {
	// Recipe is the digest of the recipe the script was rendered from.
	Recipe string `json:"recipe"`
	Name   string `json:"name"`
	Format string `json:"format"`
	// Artifact is the file built, on the machine that built it.
	Artifact string `json:"artifact"`
	// SHA256 and Size are the artifact's, read after it was written.
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// SourceDigest is sha256:<hex> of the source file, or the base image's
	// digest; empty when the builder could not tell (buildah, a tag).
	SourceDigest string `json:"source_digest"`
	// ImageID is an OCI image's local ID.
	ImageID string `json:"image_id"`
	// PushedDigest is the manifest digest the registry answered a push with.
	PushedDigest string `json:"pushed_digest"`
	// Tool names the builder tools and their package versions.
	Tool string `json:"tool"`
}

// ErrNoResult is output with no result line: the build did not finish.
var ErrNoResult = errors.New("imagebuild: the build printed no result line")

// ParseResult finds the result line in a build's output and checks it. A
// result whose recipe is not want (when want is set) is refused: it is some
// other build's.
func ParseResult(output, want string) (Result, error) {
	var line string
	sc := bufio.NewScanner(strings.NewReader(output))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), ResultPrefix) {
			line = strings.TrimPrefix(sc.Text(), ResultPrefix)
		}
	}
	if line == "" {
		return Result{}, ErrNoResult
	}
	var r Result
	dec := json.NewDecoder(strings.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Result{}, fmt.Errorf("imagebuild: the result line is not valid: %w", err)
	}
	switch {
	case want != "" && r.Recipe != want:
		return Result{}, fmt.Errorf("imagebuild: the result is for recipe %s, not %s", r.Recipe, want)
	case !sha256Hex.MatchString(r.SHA256):
		return Result{}, fmt.Errorf("imagebuild: the result's sha256 %q is not a SHA-256", r.SHA256)
	case r.Size <= 0:
		return Result{}, errors.New("imagebuild: the result reports an empty artifact")
	case r.Format != FormatISO && r.Format != FormatQCOW2 && r.Format != FormatOCI:
		return Result{}, fmt.Errorf("imagebuild: the result's format %q is unknown", r.Format)
	}
	return r, nil
}
