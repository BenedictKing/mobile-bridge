package acpagents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// lockPackage is the part of a package-lock.json entry the completeness check
// needs.
type lockPackage struct {
	OS                   []string          `json:"os"`
	CPU                  []string          `json:"cpu"`
	Optional             bool              `json:"optional"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
}

// missingPlatformPackage reports a native binary package that the install
// under prefix needs on this machine but does not have; empty means complete.
//
// Wrappers ship native binaries as one optional dependency per platform (the
// ~340MB Claude CLI is @anthropic-ai/claude-agent-sdk-darwin-arm64). npm drops
// an optional dependency it cannot fetch, prints nothing and still exits 0, so
// the launch entry exists but every chat fails with "native binary not found".
// After a failed download the lockfile still lists the package; after a failed
// metadata request only the parent's optionalDependencies name it, and its name
// has to tell the platform.
//
// A package counts as broken only when it declares a variant for this machine
// and none of its variants is installed. That leaves the glibc/musl choice, and
// a node whose architecture differs from the gateway's, to npm. Only variants
// restricted by cpu count: os-only ones such as fsevents are true extras.
// Without a readable lockfile nothing can be concluded and the install passes.
func missingPlatformPackage(prefix string) string {
	return missingPlatformPackageFor(prefix, npmOS(runtime.GOOS), npmCPU(runtime.GOARCH))
}

func missingPlatformPackageFor(prefix, platform, cpu string) string {
	raw, err := os.ReadFile(filepath.Join(prefix, "package-lock.json"))
	if err != nil {
		return ""
	}
	var lock struct {
		Packages map[string]lockPackage `json:"packages"`
	}
	if json.Unmarshal(raw, &lock) != nil {
		return ""
	}
	packages := make(map[string]lockPackage, len(lock.Packages))
	for key, entry := range lock.Packages {
		packages[prefixKey(key)] = entry
	}
	present := func(key string) bool {
		info, err := os.Stat(filepath.Join(prefix, filepath.FromSlash(key), "package.json"))
		return err == nil && info.Mode().IsRegular()
	}
	var missing []string
	for parent, entry := range packages {
		if len(entry.OptionalDependencies) == 0 || (parent != "" && !present(parent)) {
			continue
		}
		var wanted []string
		installed := false
		for name := range entry.OptionalDependencies {
			key := resolveLockKey(packages, parent, name)
			if key == "" {
				if strings.Contains(name, platform) && strings.Contains(name, cpu) {
					wanted = append(wanted, name)
				}
				continue
			}
			variant := packages[key]
			if !variant.Optional || len(variant.CPU) == 0 {
				continue
			}
			if present(key) {
				installed = true
				break
			}
			if npmListAllows(variant.OS, platform) && npmListAllows(variant.CPU, cpu) {
				wanted = append(wanted, name)
			}
		}
		if !installed {
			missing = append(missing, wanted...)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	sort.Strings(missing) // map order must not change the message
	return missing[0]
}

// prefixKey makes a lockfile key relative to the prefix. When the prefix path
// goes through a symlink npm writes "../../real/path/node_modules/x" instead.
func prefixKey(key string) string {
	if strings.HasPrefix(key, "../") {
		if cut := strings.Index(key, "/node_modules/"); cut >= 0 {
			return key[cut+1:]
		}
	}
	return key
}

// resolveLockKey finds the lockfile key node would load name from when required
// by parent: the parent's own node_modules first, then each enclosing one.
func resolveLockKey(packages map[string]lockPackage, parent, name string) string {
	for {
		key := "node_modules/" + name
		if parent != "" {
			key = parent + "/" + key
		}
		if _, ok := packages[key]; ok {
			return key
		}
		if parent == "" {
			return ""
		}
		if cut := strings.LastIndex(parent, "/node_modules/"); cut >= 0 {
			parent = parent[:cut]
		} else {
			parent = ""
		}
	}
}

// npmListAllows applies npm's os/cpu matching: an empty list allows anything,
// "!x" excludes x, and a list of only exclusions allows the rest.
func npmListAllows(list []string, value string) bool {
	allowed, onlyExclusions := false, true
	for _, item := range list {
		if excluded, ok := strings.CutPrefix(item, "!"); ok {
			if excluded == value {
				return false
			}
			continue
		}
		onlyExclusions = false
		if item == value || item == "any" {
			allowed = true
		}
	}
	return allowed || onlyExclusions
}

func npmOS(goos string) string {
	if goos == "windows" {
		return "win32"
	}
	return goos
}

func npmCPU(goarch string) string {
	switch goarch {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	}
	return goarch
}
