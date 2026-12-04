package transcriptwire

import "testing"

// TestCwdUnderAnyIsAPathBoundaryNotAStringPrefix — the one Go spelling of the `cwd_under` match: the
// directory itself (with or without a trailing `/`) or below it, any of several; a sibling whose NAME
// starts the same is not below it, and an empty directory matches nothing. `internal/pgstore`'s SQL
// spelling is pinned to the same cases on the Postgres tier.
func TestCwdUnderAnyIsAPathBoundaryNotAStringPrefix(t *testing.T) {
	for _, tc := range []struct {
		cwd  string
		dirs []string
		want bool
	}{
		{"/w/repo", []string{"/w/repo"}, true},
		{"/w/repo/sub/deeper", []string{"/w/repo"}, true},
		{"/w/repo", []string{"/w/repo/"}, true},
		{"/w/repo/sub", []string{"/w/repo/"}, true},
		{"/w/repo-other", []string{"/w/repo"}, false},
		{"/w/repo-other/sub", []string{"/w/repo"}, false},
		{"/w/rep", []string{"/w/repo"}, false},
		{"/w/repo-wt/sub", []string{"/w/repo", "/w/repo-wt"}, true},
		{"/w/repo", []string{""}, false},
		{"", []string{"/w/repo"}, false},
		{"/anything", []string{"/"}, true},
		{"/w/repo", nil, false},
	} {
		if got := CwdUnderAny(tc.cwd, tc.dirs); got != tc.want {
			t.Errorf("CwdUnderAny(%q, %q) = %v, want %v", tc.cwd, tc.dirs, got, tc.want)
		}
	}
}
