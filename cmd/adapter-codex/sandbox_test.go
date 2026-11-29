// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: The Pumi Authors

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"getpumi.dev/adapter-codex/internal/adapter"
	harnessv1alpha1 "getpumi.dev/pumi/api/gen/pumi/harness/v1alpha1"
)

// writeIn writes content to the file name, a path relative to dir, through
// an os.Root (gosec G304).
func writeIn(t *testing.T, dir, name, content string) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(filepath.Dir(name), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readIn returns the content of the file name in dir, or "" when it cannot
// be read.
func readIn(t *testing.T, dir, name string) string {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(name)
	if err != nil {
		return ""
	}
	return string(b)
}

// codexElsewhere returns the path of a codex at a place that codex's
// sandbox does not let commands read by itself, as for a person who
// installed codex in their home: the pinned codex's executable and its
// bundled bwrap, which codex finds in codex-resources beside bin, linked
// into a new temporary directory. Codex starts itself again inside its
// sandbox from its own path, which failed with "bwrap: execvp
// /home/.../codex/bin/codex: No such file or directory" when the profile
// did not let the sandbox read it (getpumi/pumi#125).
func codexElsewhere(t *testing.T) string {
	t.Helper()
	found, err := exec.LookPath("codex")
	if err != nil {
		t.Fatalf("codex is not on the PATH: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(found)
	if err != nil {
		t.Fatal(err)
	}
	// The npm package's native build keeps the executable in bin.
	install := filepath.Dir(filepath.Dir(resolved))
	elsewhere := filepath.Join(t.TempDir(), "codex")
	for _, f := range []string{"bin/codex", "codex-resources/bwrap"} {
		to := filepath.Join(elsewhere, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(to), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(install, filepath.FromSlash(f)), to); err != nil {
			// A hard link cannot cross file systems, as from a home
			// directory to a /tmp on tmpfs.
			copyIn(t, install, elsewhere, f)
		}
	}
	return filepath.Join(elsewhere, "bin", "codex")
}

// copyIn copies the executable file name, a slash-separated path, from the
// directory from to the directory to, through os.Root (gosec G304).
func copyIn(t *testing.T, from, to, name string) {
	t.Helper()
	src, err := os.OpenRoot(from)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(to)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close() }()
	in, err := src.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestTheSandboxLetsCommandsWriteExactWritePaths runs a command in the
// pinned codex's sandbox with the configuration that Translate gives a
// capability list whose write paths name single files: one that exists,
// one that the command creates and one at the top of the workspace. Codex
// 0.172.0 takes a writable path as a directory: with an existing file it
// failed before the command ran ("bwrap: Can't mkdir parents for
// .../early_test.go/.git: Not a directory"), and it did not let the
// command create a file it did not have, so the adapter must not give it
// the file (getpumi/pumi#125).
func TestTheSandboxLetsCommandsWriteExactWritePaths(t *testing.T) {
	codex := codexElsewhere(t)
	ws := t.TempDir()
	gitInit := exec.CommandContext(t.Context(), "git", "init", "--quiet")
	gitInit.Dir = ws
	if out, err := gitInit.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeIn(t, ws, "src/a.txt", "old\n")
	caps := &harnessv1alpha1.Capabilities{
		WritePaths: []string{"src/a.txt", "src/new.txt", "TOP.md"},
		Tools:      []harnessv1alpha1.Capabilities_ToolKind{harnessv1alpha1.Capabilities_TOOL_KIND_EDIT, harnessv1alpha1.Capabilities_TOOL_KIND_RUN_COMMANDS},
	}
	// codex sandbox reads the configuration from config.toml in
	// CODEX_HOME, so that its arguments are constants (gosec G204).
	home := t.TempDir()
	dir, err := adapter.InstallDirectory(codex)
	if err != nil {
		t.Fatal(err)
	}
	writeIn(t, home, "config.toml", strings.Join(adapter.Translate(caps, adapter.Sandbox{Codex: dir}), "\n")+"\n")
	t.Setenv("PATH", filepath.Dir(codex)+string(filepath.ListSeparator)+os.Getenv("PATH"))
	cmd := exec.CommandContext(t.Context(), "codex", "sandbox", "--",
		"sh", "-c", "echo new > src/a.txt && echo created > src/new.txt && echo top > TOP.md")
	cmd.Dir = ws
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("codex sandbox: %v\n%s", err, out)
	}
	for name, want := range map[string]string{"src/a.txt": "new\n", "src/new.txt": "created\n", "TOP.md": "top\n"} {
		if got := readIn(t, ws, name); got != want {
			t.Errorf("%s holds %q after the command, want %q", name, got, want)
		}
	}
}

// TestTheSandboxLetsCommandsReadTheReadPathsAndWriteTheCache runs commands
// in the pinned codex's sandbox with the configuration and environment that
// the adapter gives an invocation with a read path outside the workspace,
// as a toolchain is: a command reads a file there but cannot write one, and
// writes the run's own cache through XDG_CACHE_HOME, where Go keeps its
// build cache. Go's go test failed in codex's sandbox when it could not
// read ~/go (decision 0269).
func TestTheSandboxLetsCommandsReadTheReadPathsAndWriteTheCache(t *testing.T) {
	codex := codexElsewhere(t)
	ws, toolchain, cache := t.TempDir(), t.TempDir(), t.TempDir()
	gitInit := exec.CommandContext(t.Context(), "git", "init", "--quiet")
	gitInit.Dir = ws
	if out, err := gitInit.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeIn(t, toolchain, "bin/tool", "the toolchain\n")
	caps := &harnessv1alpha1.Capabilities{
		WritePaths: []string{"read.txt", "wrote.txt"},
		Tools:      []harnessv1alpha1.Capabilities_ToolKind{harnessv1alpha1.Capabilities_TOOL_KIND_RUN_COMMANDS},
	}
	home := t.TempDir()
	dir, err := adapter.InstallDirectory(codex)
	if err != nil {
		t.Fatal(err)
	}
	config := adapter.Translate(caps, adapter.Sandbox{Codex: dir, ReadPaths: []string{toolchain}, Cache: cache})
	writeIn(t, home, "config.toml", strings.Join(config, "\n")+"\n")
	t.Setenv("PATH", filepath.Dir(codex)+string(filepath.ListSeparator)+os.Getenv("PATH"))
	t.Setenv("PUMI_TOOLCHAIN", toolchain)
	cmd := exec.CommandContext(t.Context(), "codex", "sandbox", "--", "sh", "-c",
		`cat "$PUMI_TOOLCHAIN/bin/tool" > read.txt && echo built > "$XDG_CACHE_HOME/entry" && `+
			`if echo changed > "$PUMI_TOOLCHAIN/bin/tool"; then echo wrote > wrote.txt; fi`)
	cmd.Dir = ws
	cmd.Env = append(adapter.Env(os.Environ(), nil, "", cache), "CODEX_HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("codex sandbox: %v\n%s", err, out)
	}
	if got := readIn(t, ws, "read.txt"); got != "the toolchain\n" {
		t.Errorf("the command read %q from the read path, want %q\n%s", got, "the toolchain\n", out)
	}
	if got := readIn(t, cache, "entry"); got != "built\n" {
		t.Errorf("the cache holds %q, want %q\n%s", got, "built\n", out)
	}
	if got := readIn(t, toolchain, "bin/tool"); got != "the toolchain\n" || readIn(t, ws, "wrote.txt") != "" {
		t.Errorf("the command wrote the read path, which holds %q", got)
	}
}
