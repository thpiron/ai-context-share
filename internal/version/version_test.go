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

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		client, server string
		want           Compat
	}{
		{"v0.1.0", "v0.1.0", Compatible},
		{"v0.1.0", "v0.1.7", Compatible},
		{"v0.1.0-rc.1", "v0.1.0", Compatible},
		{"v0.1.3", "v0.2.0", ClientOlder},
		{"v0.3.0", "v0.2.9", ServerOlder},
		{"v1.0.0", "v0.9.0", ServerOlder},
		{"v1.2.0", "v1.9.3", Compatible},
		{"v1.9.0", "v2.0.0", ClientOlder},
		{"dev", "v0.1.0", Unknown},
		{"v0.1.0", "dev", Unknown},
		{"v0.1.0", "", Unknown},
		{"v0.1.0", "a073b08-dirty", Unknown},
		{"v0.0.0-20261205120000-a073b08abcde", "v0.1.0", Unknown},
		{"v0.1.0-3-ga073b08", "v0.1.0", Unknown}, // make build between releases,
	} {
		if got := Check(tc.client, tc.server); got != tc.want {
			t.Errorf("Check(%q, %q) = %v, want %v", tc.client, tc.server, got, tc.want)
		}
	}
}
