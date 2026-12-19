package cli

import "testing"

// A binary from `go install module@latest` has no -ldflags: without the
// module's own version every such build would report the same name.
func TestModuleVersionNamesAnUnstampedBuild(t *testing.T) {
	for _, tc := range []struct{ stamped, module, want string }{
		{devVersion, "v0.0.0-20261202172812-fc8387918842", "v0.0.0-20261202172812-fc8387918842"},
		{devVersion, "v1.2.3", "v1.2.3"},
		{devVersion, "(devel)", devVersion},
		{devVersion, "", devVersion},
		{"v1.2.3", "v0.0.0-20261202172812-fc8387918842", "v1.2.3"}, // make and releases decide
	} {
		if got := buildVersion(tc.stamped, tc.module); got != tc.want {
			t.Errorf("buildVersion(%q, %q) = %q, want %q", tc.stamped, tc.module, got, tc.want)
		}
	}
}
