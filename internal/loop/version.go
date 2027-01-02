package loop

import (
	"runtime/debug"
	"strings"
)

// version is set by release ldflags. Empty means derive it from Go build info
// so `go install ...@vX.Y.Z` reports the module version instead of "dev".
var version = ""
var commit = ""

func buildVersion() string {
	if version != "" {
		return strings.TrimPrefix(version, "v")
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		return versionFromBuildInfo(build)
	}
	return "dev"
}

func versionFromBuildInfo(build *debug.BuildInfo) string {
	if build == nil || build.Main.Version == "" || build.Main.Version == "(devel)" {
		return "dev"
	}
	return strings.TrimPrefix(build.Main.Version, "v")
}

func versionCommit() string {
	if commit != "" {
		return commit
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range build.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return "unknown"
}
