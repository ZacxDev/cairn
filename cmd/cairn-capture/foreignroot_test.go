package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestARunShipsEveryForeignClaudeRoot is the binary's wiring of `-foreign-claude-root`: repeated,
// each root's sessions reach the worker beside the host root's, and a missing root is no sessions,
// not a failure (a volume removed between two passes).
func TestARunShipsEveryForeignClaudeRoot(t *testing.T) {
	p := newRunPod(t, true)
	home, tokenFile, env := runWorld(t, runToken)
	var roots []string
	for i, id := range []string{"s-pod-a", "s-pod-b"} {
		root := filepath.Join(home, fmt.Sprintf("volume-%d", i), "projects")
		proj := filepath.Join(root, "-work")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for j := 0; j <= i+1; j++ { // 2 and 3 records: distinct from the host session's 5
			fmt.Fprintf(&b, `{"type":"user","sessionId":%q,"cwd":"/work","message":{"role":"user","content":"line %d"}}`+"\n", id, j)
		}
		if err := os.WriteFile(filepath.Join(proj, id+".jsonl"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		roots = append(roots, "-foreign-claude-root", root)
	}
	roots = append(roots, "-foreign-claude-root", filepath.Join(home, "gone", "projects"))
	args := append([]string{"--run", "-host", "host-a", "-worker", p.url, "-capture-token-file", tokenFile,
		"-foreign-root-base", home}, roots...)
	var errb bytes.Buffer
	if code := run(args, &bytes.Buffer{}, &errb, env); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for id, want := range map[string]int{"s-0001": 5, "s-pod-a": 2, "s-pod-b": 3} {
		recs, err := p.arc.ReadStream(id, "main")
		if err != nil || len(recs) != want {
			t.Fatalf("%s: stored %d records (%v), want %d\n%s", id, len(recs), err, want, errb.String())
		}
	}
}

// TestAMalformedForeignRootIsAUsageError: a value that is neither an absolute DIR nor OWNER=DIR is
// refused before anything is read.
func TestAMalformedForeignRootIsAUsageError(t *testing.T) {
	for _, v := range []string{"relative/projects", "=/abs", "a/b=/abs", "owner=relative"} {
		home := t.TempDir()
		code := run([]string{"--dry-run", "-claude-root", filepath.Join(home, "none"), "-foreign-root-base", "/abs",
			"-foreign-claude-root", v},
			&bytes.Buffer{}, &bytes.Buffer{}, envOf(map[string]string{"HOME": home, "XDG_STATE_HOME": filepath.Join(home, "x"),
				"CAIRN_CONFIG": filepath.Join(home, "cfg")}))
		if code != exitUsage {
			t.Fatalf("-foreign-claude-root %q: exit %d, want %d", v, code, exitUsage)
		}
	}
}

// TestAForeignRootNeedsABaseItLiesBeneath: no `-foreign-root-base`, a relative one, or a root
// outside it is a usage error — a foreign root is only ever resolved from an operator-owned base.
func TestAForeignRootNeedsABaseItLiesBeneath(t *testing.T) {
	for _, args := range [][]string{
		{"-foreign-claude-root", "/vol/projects"},
		{"-foreign-root-base", "rel/base", "-foreign-claude-root", "/vol/projects"},
		{"-foreign-root-base", "/base", "-foreign-claude-root", "/elsewhere/projects"},
		{"-foreign-root-base", "/base", "-foreign-claude-root", "/base"},
		{"-foreign-root-base", "/base", "-foreign-claude-root", "o=/base/../etc"},
	} {
		home := t.TempDir()
		code := run(append([]string{"--dry-run", "-claude-root", filepath.Join(home, "none")}, args...),
			&bytes.Buffer{}, &bytes.Buffer{}, envOf(map[string]string{"HOME": home, "XDG_STATE_HOME": filepath.Join(home, "x"),
				"CAIRN_CONFIG": filepath.Join(home, "cfg")}))
		if code != exitUsage {
			t.Fatalf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}
