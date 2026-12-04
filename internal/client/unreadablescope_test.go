package client

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ZacxDev/cairn/internal/envalias"
)

// The coverage the retired parity harness used to give, replaced by Go tests against the
// real CLI entry point (`Run`): an unreadable SCOPE DIRECTORY on `recall` and `validate`,
// and the alias deprecation line on stderr. (`recall` and `validate` over an unreadable
// ENTRY are `TestAnUnreadableEntryIsReportedWithTheORACLESSentenceAtExitThree`.)

func unreadableScopeDirHost(t *testing.T) (home, dir string) {
	t.Helper()
	home = oneInstanceHost(t)
	dir = filepath.Join(home, ".cache", "subsystem-store", "alpha-notes")
	// Reachability control: the scope directory must exist, hold an entry, and be
	// readable BEFORE the chmod, or "the read failed" would measure an absence.
	if names, err := os.ReadDir(dir); err != nil || len(names) == 0 {
		t.Fatalf("the fixture never seeded a readable scope directory: %v %v", names, err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("running with privileges that read a mode-000 directory; the condition cannot be built")
	}
	return home, dir
}

func TestAnUnreadableScopeDirectoryIsReportedWithTheReadersSentenceAtExitThree(t *testing.T) {
	for _, verb := range []string{"recall", "validate"} {
		t.Run(verb, func(t *testing.T) {
			_, dir := unreadableScopeDirHost(t)
			code, stdout, stderr := runCLI(t, verb, "--scope", "alpha-notes", "--no-sync")
			if code != ExitUnreachableNoCache {
				t.Fatalf("an unreadable scope directory exits %d, got %d\nstdout: %s\nstderr: %s",
					ExitUnreachableNoCache, code, stdout, stderr)
			}
			if !strings.Contains(stderr, "index entry unreadable: under ") {
				t.Fatalf("the reader's own sentence must name the store, got:\n%s", stderr)
			}
			if !strings.Contains(stderr, "the store was not fully read") {
				t.Fatalf("…and must say the read was INCOMPLETE, got:\n%s", stderr)
			}
			wantTail := "(PermissionError: [Errno 13] Permission denied: '" + dir + "')"
			if !strings.Contains(stderr, wantTail) {
				t.Fatalf("the OS-error tail must name the DIRECTORY, want %q in:\n%s", wantTail, stderr)
			}
			if strings.Contains(stdout, "nothing recorded") {
				t.Fatalf("an unreadable scope must never read as an empty one:\n%s", stdout)
			}
		})
	}
}

// A `SUBSYSTEM_STORE_*` alias in the ENVIRONMENT reaches the CLI and is announced on
// STDERR — once, naming its replacement — and never on stdout. Through `Run`, the CLI's
// own entry point, which is where the sink is wired (`SetDeprecationSink`).
func TestAnEnvironmentAliasIsAnnouncedOnStderrByTheCLI(t *testing.T) {
	home := oneInstanceHost(t) // sets SUBSYSTEM_STORE_URL / _TOKEN, not the new names
	_ = home
	t.Setenv("CAIRN_URL", "")
	t.Setenv("CAIRN_TOKEN", "")
	os.Unsetenv("CAIRN_URL")
	os.Unsetenv("CAIRN_TOKEN")
	envalias.ResetWarnedForTest()
	t.Cleanup(envalias.ResetWarnedForTest)

	code, stdout, stderr := runCLI(t, "doctor", "--no-sync")
	_ = code // doctor's verdict is not the subject; the announcement is
	want := "cairn: $SUBSYSTEM_STORE_URL is a deprecated alias for $CAIRN_URL."
	if !strings.Contains(stderr, want) {
		t.Fatalf("no deprecation line for the env alias; want %q in stderr:\n%s", want, stderr)
	}
	if strings.Count(stderr, want) != 1 {
		t.Fatalf("the line must appear ONCE, got %d:\n%s", strings.Count(stderr, want), stderr)
	}
	if strings.Contains(stdout, "deprecated alias") {
		t.Fatalf("the deprecation line leaked onto stdout:\n%s", stdout)
	}
}
