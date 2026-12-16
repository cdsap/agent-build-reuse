package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// FlagValue returns the first value passed for flag, supporting both
// "--flag value" and "--flag=value".
func FlagValue(args []string, flag string) string {
	prefix := flag + "="
	for i := 0; i < len(args); i++ {
		if args[i] == flag && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(args[i], prefix) {
			return strings.TrimPrefix(args[i], prefix)
		}
	}
	return ""
}

// FlagValueOr returns FlagValue(args, flag) or fallback if empty.
func FlagValueOr(args []string, flag, fallback string) string {
	if v := FlagValue(args, flag); v != "" {
		return v
	}
	return fallback
}

// FlagValues returns all values passed for a repeatable flag.
func FlagValues(args []string, flag string) []string {
	prefix := flag + "="
	var vals []string
	for i := 0; i < len(args); i++ {
		if args[i] == flag && i+1 < len(args) {
			vals = append(vals, args[i+1])
			i++
		} else if strings.HasPrefix(args[i], prefix) {
			vals = append(vals, strings.TrimPrefix(args[i], prefix))
		}
	}
	return vals
}

// HasFlag returns true when flag is present in args.
func HasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

// ResolveToken reads a secret/token from a CLI flag, falling back to an environment variable.
func ResolveToken(args []string, flag, envVar string) string {
	if v := strings.TrimSpace(FlagValue(args, flag)); v != "" {
		return v
	}
	if envVar != "" {
		return strings.TrimSpace(os.Getenv(envVar))
	}
	return ""
}

// BearerHeader formats a raw token as an HTTP Authorization header unless an
// explicit scheme ("Bearer " or "Basic ") is already present.
func BearerHeader(token string) string {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "bearer ") || strings.HasPrefix(lower, "basic ") {
		return trimmed
	}
	return "Bearer " + trimmed
}

// RepoIDFromDir derives a stable default repository ID from the working directory basename.
func RepoIDFromDir(dir string) string {
	name := filepath.Base(dir)
	if name == "" || name == "." || name == "/" {
		return "local-repo"
	}
	return name
}

// CurrentCompatibility constructs default CompatibilityRequirements for the host runtime
// and applies any CLI flag overrides (--gradle-version, --java-major, --java-vendor,
// --os-family, --os-arch).
func CurrentCompatibility(args []string) model.CompatibilityRequirements {
	osFamily := runtime.GOOS
	if osFamily == "darwin" {
		osFamily = "mac"
	}
	osArch := runtime.GOARCH
	if osArch == "arm64" {
		osArch = "aarch64"
	}
	compat := model.CompatibilityRequirements{
		GradleVersion:    FlagValueOr(args, "--gradle-version", "9.7.1"),
		JavaMajorVersion: detectJavaMajor(),
		JavaVendor:       "unknown",
		OSFamily:         osFamily,
		OSArch:           osArch,
		PluginVersions:   map[string]string{},
	}
	if v := FlagValue(args, "--java-major"); v != "" {
		compat.JavaMajorVersion = v
	}
	if v := FlagValue(args, "--java-vendor"); v != "" {
		compat.JavaVendor = v
	}
	if v := FlagValue(args, "--os-family"); v != "" {
		compat.OSFamily = v
	}
	if v := FlagValue(args, "--os-arch"); v != "" {
		compat.OSArch = v
	}
	if v := strings.ToLower(strings.TrimSpace(FlagValue(args, "--build-system"))); v != "" {
		compat.BuildSystem = v
	} else if HasFlag(args, "--auto-discover-xcode") {
		compat.BuildSystem = "xcode"
	} else if HasFlag(args, "--auto-discover-swiftpm") {
		compat.BuildSystem = "swiftpm"
	} else if HasFlag(args, "--auto-discover-go") {
		compat.BuildSystem = "go"
	} else if HasFlag(args, "--auto-discover-node") {
		compat.BuildSystem = "node"
	} else if HasFlag(args, "--auto-discover-rust") {
		compat.BuildSystem = "rust"
	} else if HasFlag(args, "--auto-discover-ninja") {
		compat.BuildSystem = "ninja"
	}
	if v := FlagValue(args, "--xcode-version"); v != "" {
		compat.XcodeVersion = v
	}
	if v := FlagValue(args, "--xcode-build"); v != "" {
		compat.XcodeBuild = v
	}
	if v := FlagValue(args, "--swift-version"); v != "" {
		compat.SwiftVersion = v
	}
	if v := FlagValue(args, "--sdk-version"); v != "" {
		compat.SDKVersion = v
	}
	if v := FlagValue(args, "--rust-version"); v != "" {
		compat.RustVersion = v
	}
	if v := FlagValue(args, "--cargo-version"); v != "" {
		compat.CargoVersion = v
	}
	if v := FlagValue(args, "--rust-target"); v != "" {
		compat.RustTarget = v
	}
	if v := FlagValue(args, "--cmake-version"); v != "" {
		compat.CMakeVersion = v
	}
	if v := FlagValue(args, "--ninja-version"); v != "" {
		compat.NinjaVersion = v
	}
	if v := FlagValue(args, "--compiler-version"); v != "" {
		compat.CompilerVersion = v
	}
	if compat.BuildSystem == "go" {
		compat.GoVersion = FlagValue(args, "--go-version")
		if compat.GoVersion == "" {
			compat.GoVersion = DetectGoVersion()
		}
	} else if compat.BuildSystem == "node" {
		compat.NodeVersion = FlagValue(args, "--node-version")
		if compat.NodeVersion == "" {
			compat.NodeVersion = DetectNodeVersion()
		}
	} else if compat.BuildSystem == "xcode" {
		if compat.XcodeVersion == "" || compat.XcodeBuild == "" {
			v, b := DetectXcodeVersion()
			if compat.XcodeVersion == "" {
				compat.XcodeVersion = v
			}
			if compat.XcodeBuild == "" {
				compat.XcodeBuild = b
			}
		}
		if compat.SwiftVersion == "" {
			compat.SwiftVersion = DetectSwiftVersion()
		}
	} else if compat.BuildSystem == "swiftpm" {
		if compat.SwiftVersion == "" {
			compat.SwiftVersion = DetectSwiftVersion()
		}
	} else if compat.BuildSystem == "rust" {
		if compat.RustVersion == "" {
			compat.RustVersion = DetectRustVersion()
		}
		if compat.CargoVersion == "" {
			compat.CargoVersion = DetectCargoVersion()
		}
	} else if compat.BuildSystem == "ninja" || compat.BuildSystem == "cmake" {
		if compat.CMakeVersion == "" {
			compat.CMakeVersion = DetectCMakeVersion()
		}
		if compat.NinjaVersion == "" {
			compat.NinjaVersion = DetectNinjaVersion()
		}
		if compat.CompilerVersion == "" {
			compat.CompilerVersion = DetectCompilerVersion()
		}
	}
	return compat
}

// DetectXcodeVersion invokes `xcodebuild -version` and extracts (version, build), e.g. ("16.2", "16C5032a").
func DetectXcodeVersion() (version, build string) {
	out, err := exec.Command("xcodebuild", "-version").CombinedOutput()
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Xcode ") {
			version = strings.TrimSpace(strings.TrimPrefix(line, "Xcode "))
		} else if strings.HasPrefix(line, "Build version ") {
			build = strings.TrimSpace(strings.TrimPrefix(line, "Build version "))
		}
	}
	return version, build
}

// DetectSwiftVersion invokes `swift --version` and extracts the Swift version (e.g. "6.0.3").
func DetectSwiftVersion() string {
	out, err := exec.Command("swift", "--version").CombinedOutput()
	if err != nil {
		return ""
	}
	text := string(out)
	if idx := strings.Index(text, "Swift version "); idx >= 0 {
		rest := text[idx+len("Swift version "):]
		if end := strings.IndexAny(rest, " (\r\n"); end > 0 {
			return strings.TrimSpace(rest[:end])
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

// DetectRustVersion invokes `rustc --version` and extracts the rustc version (e.g. "1.86.0").
func DetectRustVersion() string {
	out, err := exec.Command("rustc", "--version").CombinedOutput()
	if err != nil {
		return ""
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) >= 2 && fields[0] == "rustc" {
		return fields[1]
	}
	return ""
}

// DetectCargoVersion invokes `cargo --version` and extracts the cargo version (e.g. "1.86.0").
func DetectCargoVersion() string {
	out, err := exec.Command("cargo", "--version").CombinedOutput()
	if err != nil {
		return ""
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) >= 2 && fields[0] == "cargo" {
		return fields[1]
	}
	return ""
}

// DetectCMakeVersion invokes `cmake --version` and extracts the CMake version (e.g. "3.31.6").
func DetectCMakeVersion() string {
	out, err := exec.Command("cmake", "--version").CombinedOutput()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "cmake version ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "cmake version "))
		}
	}
	return ""
}

// DetectNinjaVersion invokes `ninja --version` and returns the trimmed version string (e.g. "1.12.1").
func DetectNinjaVersion() string {
	out, err := exec.Command("ninja", "--version").CombinedOutput()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > 0 {
		return strings.TrimSpace(lines[0])
	}
	return ""
}

// DetectCompilerVersion invokes `$CXX --version` (or `c++ --version`) and returns its first line.
func DetectCompilerVersion() string {
	compiler := strings.TrimSpace(os.Getenv("CXX"))
	if compiler == "" {
		compiler = "c++"
	}
	out, err := exec.Command(compiler, "--version").CombinedOutput()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > 0 {
		return strings.TrimSpace(lines[0])
	}
	return ""
}

func detectJavaMajor() string {
	out, err := exec.Command("java", "-version").CombinedOutput()
	if err != nil {
		return "21"
	}
	text := string(out)
	if idx := strings.Index(text, `version "`); idx >= 0 {
		rest := text[idx+len(`version "`):]
		if dot := strings.IndexAny(rest, `."`); dot > 0 {
			return rest[:dot]
		}
	}
	return "21"
}

func DetectGoVersion() string {
	out, err := exec.Command("go", "version").Output()
	if err == nil {
		fields := strings.Fields(string(out))
		if len(fields) >= 3 {
			return fields[2]
		}
	}
	return ""
}

func DetectNodeVersion() string {
	out, err := exec.Command("node", "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
