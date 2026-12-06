// Package version says which release this binary is and which exact build.
//
// Nothing here is typed in by hand. Version is the newest "## [x.y.z]" heading
// of CHANGELOG.md, stamped by the Makefile; the CHANGELOG has to be edited to
// ship anyway, so it is the one place a release number lives. Build is
// `git describe --tags --always --dirty`, which tells apart two binaries that
// report the same release.
package version

import (
	"runtime/debug"
	"strings"
)

var (
	// Version is stamped by the Makefile from CHANGELOG.md's top entry.
	Version = ""
	// Build is stamped by the Makefile from `git describe --tags --always --dirty`.
	Build = ""
)

// init fills in whatever the linker didn't, so a plain `go build` still
// reports something true: the toolchain embeds the VCS revision and a dirty
// flag on its own, and the module version for `go install ...@version`.
func init() {
	if Version != "" && Build != "" {
		return
	}
	v, b := fromBuildInfo()
	if Version == "" {
		Version = v
	}
	if Build == "" {
		Build = b
	}
}

func fromBuildInfo() (version, build string) {
	version = "dev"
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return version, ""
	}
	if isRelease(bi.Main.Version) {
		version = strings.TrimPrefix(bi.Main.Version, "v")
	}
	var revision string
	var modified bool
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if revision == "" {
		return version, ""
	}
	if len(revision) > 7 {
		revision = revision[:7]
	}
	if modified {
		revision += "-dirty"
	}
	return version, revision
}

// isRelease reports whether a module version names an actual release. For an
// untagged commit the toolchain synthesizes a pseudo-version such as
// v0.0.0-20250102030405-0123456789ab+dirty; it is valid semver but not a
// release, and the giveaways are the build metadata and the 14-digit timestamp.
func isRelease(v string) bool {
	if !strings.HasPrefix(v, "v") || strings.Contains(v, "+") {
		return false
	}
	for part := range strings.SplitSeq(v, "-") {
		if len(part) == 14 && isDigits(part) {
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// Full renders the release with its build id when there is one.
func Full() string { return join(Version, Build) }

// join drops a build id that only repeats the release: on a tagged commit
// `git describe` returns the tag itself, so a clean release prints "0.1.0"
// while a build off a later commit prints "0.1.0 (v0.1.0-3-g0123456)".
func join(version, build string) string {
	if build == "" || build == version || build == "v"+version {
		return version
	}
	return version + " (" + build + ")"
}
