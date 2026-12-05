package version

import "testing"

func TestSemver(t *testing.T) {
	defer func(v string) { Version = v }(Version)
	for in, want := range map[string]string{
		"v1.2.3": "1.2.3", "1.2.3": "1.2.3", "v0.1.0-rc.1": "0.1.0-rc.1",
		"dev": "0.0.0-dev", "a073b08-dirty": "0.0.0-dev", "v1.2.3-0.20261205-a073b08": "1.2.3-0.20261205-a073b08",
	} {
		Version = in
		if got := Semver(); got != want {
			t.Errorf("Semver(%q) = %q, want %q", in, got, want)
		}
	}
}
