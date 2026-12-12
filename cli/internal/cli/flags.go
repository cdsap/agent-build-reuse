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
	return compat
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
