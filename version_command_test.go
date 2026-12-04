package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	version "github.com/soulteary/version-kit/v4"
)

type versionErrorWriter struct{}

func (versionErrorWriter) Write([]byte) (int, error) { return 0, errors.New("synthetic write failure") }

func TestVersionCommandUsesNativeVersionMetadata(t *testing.T) {
	var output bytes.Buffer
	handled, err := handleVersionCommand([]string{"--version"}, &output)
	if !handled || err != nil {
		t.Fatalf("version command: handled=%v err=%v", handled, err)
	}
	var got version.Info
	if err := json.Unmarshal(output.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got != *version.Default() || !strings.HasSuffix(output.String(), "\n") {
		t.Fatal("version output must preserve native metadata without truncation or normalization")
	}
}

func TestVersionCommandRejectsCombinationsWithoutStartupFallback(t *testing.T) {
	for _, args := range [][]string{{"--version=true"}, {"--version=false"}, {"--version", "extra"}, {"--port", "8080", "--version"}, {"--", "--version"}} {
		var output bytes.Buffer
		handled, err := handleVersionCommand(args, &output)
		if !handled || err == nil || output.Len() != 0 {
			t.Fatalf("invalid version arguments were not refused: %q", args)
		}
	}
	for _, args := range [][]string{nil, {"--port", "8080"}, {"-version"}, {"-v"}, {"--unknown"}} {
		handled, err := handleVersionCommand(args, io.Discard)
		if handled || err != nil {
			t.Fatalf("ordinary argument handling changed: %q", args)
		}
	}
}

func TestVersionCommandWriteFailureDoesNotFallThrough(t *testing.T) {
	handled, err := handleVersionCommand([]string{"--version"}, versionErrorWriter{})
	if !handled || err == nil {
		t.Fatal("output failure must remain a handled, failed version command")
	}
}

func buildVersionCommandFixture(t *testing.T) string {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal("Go tool required to verify the real linker metadata path")
	}
	// Both limits only bound a hang. What the test checks is what the program
	// writes and how it exits, so the limits are sized for a loaded machine: the
	// first start of a freshly linked binary alone has been seen to take longer
	// than five seconds there.
	const buildLimit = 10 * time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), buildLimit)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "warden-version-test")
	// These are explicit synthetic linker values, never release identity claims.
	flags := "-w -s -X github.com/soulteary/version-kit/v4.Version=version-command-test -X github.com/soulteary/version-kit/v4.Commit=synthetic-full-commit -X github.com/soulteary/version-kit/v4.BuildDate=synthetic-build-date"
	// #nosec G204 -- goTool is the host Go toolchain resolved from PATH, not application input.
	build := exec.CommandContext(ctx, goTool, "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-ldflags", flags, "-o", binary, ".")
	build.Env = []string{"CGO_ENABLED=0", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off"}
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SystemRoot", "WINDIR", "PATHEXT", "GOROOT", "GOMODCACHE", "GOCACHE", "TMPDIR", "TEMP", "TMP"} {
		if value, ok := os.LookupEnv(key); ok {
			build.Env = append(build.Env, key+"="+value)
		}
	}
	if output, buildErr := build.CombinedOutput(); buildErr != nil {
		if ctx.Err() != nil {
			t.Fatalf("build version fixture: not finished within %s\n%s", buildLimit, output)
		}
		t.Fatalf("build version fixture: %v\n%s", buildErr, output)
	}
	return binary
}

func TestVersionCommandBinaryEarlyExit(t *testing.T) {
	binary := buildVersionCommandFixture(t)
	// No inherited application configuration or secrets. If startup is reached,
	// this nonexistent config must fail before any service can be initialized.
	env := []string{"CONFIG_FILE=" + filepath.Join(t.TempDir(), "absent.json"), "REDIS_ENABLED=true", "REDIS_ADDR=127.0.0.1:1"}
	run := func(args []string, stdout io.Writer) (string, error) {
		t.Helper()
		const runLimit = 2 * time.Minute
		probe, stop := context.WithTimeout(context.Background(), runLimit)
		defer stop()
		// #nosec G204 -- binary was built above in this test's owned t.TempDir; arguments are fixed test cases.
		cmd := exec.CommandContext(probe, binary, args...)
		cmd.Env = env
		cmd.Stdout = stdout
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		returnErr := cmd.Run()
		if probe.Err() != nil {
			// A process killed at the limit is a hang; say so instead of
			// reporting the bare "signal: killed".
			t.Fatalf("%q did not exit within %s: %v stderr=%q", args, runLimit, returnErr, stderr.String())
		}
		return stderr.String(), returnErr
	}
	var output bytes.Buffer
	stderr, err := run([]string{"--version"}, &output)
	if err != nil || stderr != "" {
		t.Fatalf("metadata-only command failed: %v stderr=%q", err, stderr)
	}
	assertVersionFixtureMetadata(t, output.Bytes())
	output.Reset()
	stderr, err = run([]string{"--version", "--port", "8080"}, &output)
	if err == nil || stderr != "warden: version command failed\n" || output.Len() != 0 {
		t.Fatal("invalid version combination must fail before application startup")
	}
	badOutput, err := os.Open(os.DevNull) // Read-only descriptor makes stdout fail.
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := badOutput.Close(); closeErr != nil {
			t.Errorf("close broken-output fixture: %v", closeErr)
		}
	}()
	stderr, err = run([]string{"--version"}, badOutput)
	if err == nil || stderr != "warden: version command failed\n" {
		t.Fatal("real stdout failure must exit nonzero without entering application startup")
	}
}

func assertVersionFixtureMetadata(t *testing.T, output []byte) {
	t.Helper()
	var got version.Info
	if decodeErr := json.Unmarshal(output, &got); decodeErr != nil {
		t.Fatal("expected only JSON metadata, without the startup banner")
	}
	if got.Version != "version-command-test" || got.Commit != "synthetic-full-commit" || got.BuildDate != "synthetic-build-date" || got.GoVersion == "" || got.Platform == "" {
		t.Fatal("real program did not report its actual synthetic linker metadata")
	}
}
