package projectstate

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	reWrapperVersion = regexp.MustCompile(`gradle-([0-9]+\.[0-9]+(?:\.[0-9]+)?(?:-[A-Za-z0-9.]+)?)-(?:bin|all)\.zip`)
	reIncludeCall    = regexp.MustCompile(`\binclude\s*(?:\(([^)]*)\)|([^\r\n;]+))`)
	reIncludeBuild   = regexp.MustCompile(`\bincludeBuild\s*\(\s*["']([^"']+)["']\s*\)`)
	reQuotedString   = regexp.MustCompile(`["']([^"']+)["']`)
	reSemverDir      = regexp.MustCompile(`^[0-9]+\.[0-9]+`)
)

// DetectGradleWrapperVersion reads gradle/wrapper/gradle-wrapper.properties under wsDir
// and returns the configured Gradle version (e.g. "9.7.1"), or "" if unavailable.
func DetectGradleWrapperVersion(wsDir string) string {
	data, err := os.ReadFile(filepath.Join(wsDir, "gradle", "wrapper", "gradle-wrapper.properties"))
	if err != nil {
		return ""
	}
	m := reWrapperVersion.FindSubmatch(data)
	if len(m) < 2 {
		return ""
	}
	return string(m[1])
}

// ReadPathsFile parses a newline-delimited list of relative paths, ignoring blank lines and # comments.
func ReadPathsFile(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, filepath.ToSlash(line))
	}
	return out, sc.Err()
}

// DiscoverGradlePaths inspects settings.gradle(.kts), included builds, and .gradle history
// directories to automatically build the deterministic list of logical paths to capture.
func DiscoverGradlePaths(wsDir, profile, gradleVersion string) ([]string, string, error) {
	wsAbs, err := filepath.Abs(wsDir)
	if err != nil {
		return nil, "", err
	}
	seen := map[string]bool{}
	addIfDir := func(rel string) {
		rel = filepath.ToSlash(strings.Trim(rel, "/"))
		if rel == "" || seen[rel] {
			return
		}
		full := filepath.Join(wsAbs, filepath.FromSlash(rel))
		if info, err := os.Lstat(full); err == nil && info.IsDir() {
			seen[rel] = true
		}
	}

	// Root build directory (if present)
	addIfDir("build")

	// Parse root settings.gradle.kts / settings.gradle
	rootMods, includedBuilds := parseGradleSettings(wsAbs)
	for _, mod := range rootMods {
		addIfDir(mod + "/build")
	}

	// Parse each included build (e.g. build-logic -> build-logic/convention/build)
	for _, inc := range includedBuilds {
		inc = filepath.ToSlash(strings.Trim(inc, "/"))
		if inc == "" {
			continue
		}
		addIfDir(inc + "/build")
		incAbs := filepath.Join(wsAbs, filepath.FromSlash(inc))
		subMods, _ := parseGradleSettings(incAbs)
		for _, sm := range subMods {
			addIfDir(inc + "/" + sm + "/build")
		}
	}

	detectedVer := strings.TrimSpace(gradleVersion)
	if detectedVer == "" {
		detectedVer = DetectGradleWrapperVersion(wsAbs)
	}
	if detectedVer == "" {
		detectedVer = detectDotGradleVersionDir(filepath.Join(wsAbs, ".gradle"))
	}

	if profile == ProfileIncrementalExperimental {
		addHistoryPaths := func(prefix, ver string) {
			dotGradle := ".gradle"
			if prefix != "" {
				dotGradle = prefix + "/.gradle"
			}
			if ver == "" {
				ver = detectDotGradleVersionDir(filepath.Join(wsAbs, filepath.FromSlash(dotGradle)))
			}
			if ver != "" {
				for _, sub := range []string{"executionHistory", "fileHashes", "fileChanges", "checksums"} {
					addIfDir(dotGradle + "/" + ver + "/" + sub)
				}
			}
			addIfDir(dotGradle + "/buildOutputCleanup")
		}
		addHistoryPaths("", detectedVer)
		for _, inc := range includedBuilds {
			inc = filepath.ToSlash(strings.Trim(inc, "/"))
			if inc != "" {
				addHistoryPaths(inc, detectedVer)
			}
		}
	}

	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, detectedVer, nil
}

func parseGradleSettings(dir string) (modules []string, includedBuilds []string) {
	var raw string
	for _, name := range []string{"settings.gradle.kts", "settings.gradle"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			raw = string(b)
			break
		}
	}
	if raw == "" {
		return nil, nil
	}

	modSeen := map[string]bool{}
	incSeen := map[string]bool{}

	// Strip single-line // comments before regex scanning to avoid commented-out includes.
	var cleaned strings.Builder
	for _, line := range strings.Split(raw, "\n") {
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		cleaned.WriteString(line)
		cleaned.WriteByte('\n')
	}
	text := cleaned.String()

	for _, m := range reIncludeBuild.FindAllStringSubmatch(text, -1) {
		if len(m) >= 2 {
			inc := strings.TrimSpace(m[1])
			if inc != "" && !incSeen[inc] {
				incSeen[inc] = true
				includedBuilds = append(includedBuilds, inc)
			}
		}
	}

	for _, m := range reIncludeCall.FindAllStringSubmatch(text, -1) {
		argText := m[1]
		if argText == "" {
			argText = m[2]
		}
		for _, q := range reQuotedString.FindAllStringSubmatch(argText, -1) {
			if len(q) < 2 {
				continue
			}
			rawProj := strings.TrimSpace(q[1])
			if rawProj == "" {
				continue
			}
			rel := strings.ReplaceAll(strings.TrimLeft(rawProj, ":"), ":", "/")
			if rel != "" && !modSeen[rel] {
				modSeen[rel] = true
				modules = append(modules, rel)
			}
		}
	}

	sort.Strings(modules)
	sort.Strings(includedBuilds)
	return modules, includedBuilds
}

func detectDotGradleVersionDir(dotGradleDir string) string {
	entries, err := os.ReadDir(dotGradleDir)
	if err != nil {
		return ""
	}
	var vers []string
	for _, e := range entries {
		if e.IsDir() && reSemverDir.MatchString(e.Name()) {
			vers = append(vers, e.Name())
		}
	}
	if len(vers) == 0 {
		return ""
	}
	sort.Strings(vers)
	return vers[len(vers)-1]
}
