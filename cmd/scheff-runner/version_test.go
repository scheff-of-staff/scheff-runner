package main

import (
	"os"
	"strings"
	"testing"
)

// The version is set at build time (-ldflags -X main.version=…), from the
// Makefile's VERSION through every image build, so the startup log line
// can't fall behind a release again (0.5.x logged a hard-coded version).
func TestVersionComesFromTheBuild(t *testing.T) {
	if version != "dev" {
		t.Fatalf("version = %q in the source; keep it \"dev\" and let the build set it", version)
	}
	df := readFile(t, "../../Dockerfile")
	if !strings.Contains(df, "ARG VERSION=dev") || !strings.Contains(df, "-X main.version=${VERSION}") {
		t.Fatal("Dockerfile must take ARG VERSION and build with -ldflags -X main.version=${VERSION}")
	}
	// Join continuation lines so a multi-line buildx command reads as one.
	mk := strings.ReplaceAll(readFile(t, "../../Makefile"), "\\\n", " ")
	builds := 0
	for _, line := range strings.Split(mk, "\n") {
		switch {
		case strings.Contains(line, "docker build") || strings.Contains(line, "buildx build"):
			builds++
			if !strings.Contains(line, "--build-arg VERSION=$(VERSION)") {
				t.Errorf("image build without --build-arg VERSION=$(VERSION): %s", strings.TrimSpace(line))
			}
		case strings.Contains(line, "go build"):
			if !strings.Contains(line, "-X main.version=$(VERSION)") {
				t.Errorf("go build without -X main.version=$(VERSION): %s", strings.TrimSpace(line))
			}
		}
	}
	if builds == 0 {
		t.Fatal("no image builds found in the Makefile")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
