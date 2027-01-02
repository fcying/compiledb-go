//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/urfave/cli/v2"
)

func TestCompiledbAppSecondSignalForcesExit(t *testing.T) {
	if os.Getenv("COMPILEDB_SECOND_SIGNAL_HELPER") == "1" {
		app := newApp()
		app.Action = func(ctx *cli.Context) error {
			if err := os.WriteFile(os.Getenv("COMPILEDB_SECOND_SIGNAL_MARKER"), nil, 0o644); err != nil {
				return err
			}
			<-ctx.Context.Done()
			time.Sleep(30 * time.Second)
			return nil
		}
		_ = app.Run([]string{"compiledb"})
		os.Exit(0)
	}

	marker := filepath.Join(t.TempDir(), "started")
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable failed: %v", err)
	}
	cmd := exec.Command(executable, "-test.run=^TestCompiledbAppSecondSignalForcesExit$")
	cmd.Env = append(os.Environ(), "COMPILEDB_SECOND_SIGNAL_HELPER=1", "COMPILEDB_SECOND_SIGNAL_MARKER="+marker)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	signal.Ignore(os.Interrupt)
	if err := cmd.Start(); err != nil {
		signal.Reset(os.Interrupt)
		t.Fatalf("start helper failed: %v", err)
	}
	signal.Reset(os.Interrupt)
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("helper did not start: %v", err)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("send first interrupt failed: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("send second interrupt failed: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) || exitError.ExitCode() != 128+int(syscall.SIGINT) {
			t.Fatalf("second signal did not terminate helper: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second signal did not terminate helper")
	}
}

func TestFirstSignalCancelsBlockedDiscoveryDiagnostics(t *testing.T) {
	executable := buildTestCLI(t)
	project := t.TempDir()
	makeScript := filepath.Join(project, "make")
	// The relay starts only after discovery exits. Read a single byte to
	// synchronize with it, then leave stderr blocked during cancellation.
	script := "#!/bin/sh\ndd if=/dev/zero bs=65536 count=64 >&2 2>/dev/null\n"
	err := os.WriteFile(makeScript, []byte(script), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "--no-build", "make", "--cmd", makeScript)
	cmd.Dir = project
	cmd.Env = removeTestEnvironment(os.Environ(), encodingEnvVar, "MAKEFLAGS", "GNUMAKEFLAGS")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	err = cmd.Start()
	if err != nil {
		t.Fatal(err)
	}
	var first [1]byte
	_, err = stderr.Read(first[:])
	if err != nil || first[0] != 0 {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("discovery stderr was not forwarded: %v, %v", first, err)
	}
	err = cmd.Process.Signal(syscall.SIGTERM)
	if err != nil {
		cancel()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	err = cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 128+int(syscall.SIGTERM) {
		t.Fatalf("single SIGTERM did not cancel blocked discovery: %v", err)
	}
	_, err = os.Stat(filepath.Join(project, "compile_commands.json"))
	if !os.IsNotExist(err) {
		t.Fatalf("canceled discovery wrote output: %v", err)
	}
}

func TestCompiledbAppFirstSignalCancelsFIFOInput(t *testing.T) {
	if os.Getenv("COMPILEDB_FIFO_SIGNAL_HELPER") == "1" {
		app := newApp()
		_ = app.Run([]string{
			"compiledb",
			"--parse", os.Getenv("COMPILEDB_FIFO_SIGNAL_PATH"),
			"--output", os.Getenv("COMPILEDB_FIFO_SIGNAL_OUTPUT"),
			"--no-strict",
		})
		os.Exit(0)
	}

	tmpDir := t.TempDir()
	fifo := filepath.Join(tmpDir, "build.log")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("create FIFO failed: %v", err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable failed: %v", err)
	}
	cmd := exec.Command(executable, "-test.run=^TestCompiledbAppFirstSignalCancelsFIFOInput$")
	cmd.Env = append(os.Environ(),
		"COMPILEDB_FIFO_SIGNAL_HELPER=1",
		"COMPILEDB_FIFO_SIGNAL_PATH="+fifo,
		"COMPILEDB_FIFO_SIGNAL_OUTPUT="+filepath.Join(tmpDir, "compile_commands.json"),
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper failed: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})

	time.Sleep(200 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send termination signal failed: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) || exitError.ExitCode() != 128+int(syscall.SIGTERM) {
			t.Fatalf("first signal did not cancel FIFO input: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first signal did not cancel FIFO input")
	}
}
