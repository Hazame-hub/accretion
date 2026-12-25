package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestLayoutCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runLayout([]string{"check", "-f", "../../examples/disk-layouts/lvm-cis.yaml"}, &out, &errb); code != 0 {
		t.Fatalf("check: %d %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "lvm-cis: valid") {
		t.Errorf("check said %q", out.String())
	}
	out.Reset()
	if code := runLayout([]string{"render", "-f", "../../examples/disk-layouts/data-disk.yaml", "--target", "libvirt", "--as", "kickstart"}, &out, &errb); code != 0 {
		t.Fatalf("render: %d %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "ignoredisk --only-use=vda,vdb") {
		t.Errorf("libvirt kickstart:\n%s", out.String())
	}
	if code := runLayout([]string{"render", "-f", "../../examples/disk-layouts/simple.yaml", "--as", "nope"}, &out, &errb); code != 2 {
		t.Errorf("--as nope: %d", code)
	}
}
