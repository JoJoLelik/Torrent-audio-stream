package version

import "testing"

func TestIsRelease(t *testing.T) {
	for _, v := range []string{"v0.2.0", "v1.0.0", "v0.3.0-rc1", "v10.20.30"} {
		if !isRelease(v) {
			t.Errorf("%q should count as a release", v)
		}
	}
	for _, v := range []string{
		"",
		"(devel)", // a plain local `go build`
		"0.2.0",   // module versions always carry the v
		"v0.0.0-20250102030405-0123456789ab",
		"v0.0.0-20250102030405-0123456789ab+dirty",
		"v1.2.3+incompatible",
	} {
		if isRelease(v) {
			t.Errorf("%q must not be reported as a release", v)
		}
	}
}

func TestJoin(t *testing.T) {
	for _, tt := range []struct{ version, build, want string }{
		{"0.2.0", "v0.2.0", "0.2.0"},
		{"0.2.0", "0.2.0", "0.2.0"},
		{"0.2.0", "", "0.2.0"},
		{"0.2.0", "0123456", "0.2.0 (0123456)"},
		{"0.2.0", "v0.2.0-3-g0123456", "0.2.0 (v0.2.0-3-g0123456)"},
		{"0.2.0", "v0.2.0-dirty", "0.2.0 (v0.2.0-dirty)"},
		{"dev", "0123456-dirty", "dev (0123456-dirty)"},
	} {
		if got := join(tt.version, tt.build); got != tt.want {
			t.Errorf("join(%q, %q) = %q, want %q", tt.version, tt.build, got, tt.want)
		}
	}
}
