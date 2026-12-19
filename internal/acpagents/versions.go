package acpagents

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// VersionsFileName is the gateway's ACP wrapper version config, kept in the
// data directory next to the other gateway state.
const VersionsFileName = "acp-versions.json"

const (
	// DefaultVersionSpec follows npm's latest dist-tag: every gateway start
	// checks it and upgrades when a newer release exists.
	DefaultVersionSpec = "latest"
	// ManualVersionSpec never updates an existing install (the pre-config
	// behavior); a missing install still gets the latest release.
	ManualVersionSpec = "manual"
)

// ManagedPackages maps the agent kinds whose ACP wrapper the gateway installs
// from npm to their package names.
var ManagedPackages = map[string]string{
	"claude": "@agentclientprotocol/claude-agent-acp",
	"dsh":    "@openma/deepseek-harness-acp",
	"zcode":  "zcode-acp-server",
}

var (
	exactVersionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)
	distTagPattern      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,63}$`)
)

func exactVersion(spec string) bool { return exactVersionPattern.MatchString(spec) }

// ValidVersionSpec accepts an exact version, an npm dist-tag or manual. It
// rejects ranges, URLs and paths: the value becomes part of an npm argument.
func ValidVersionSpec(spec string) bool {
	return spec == ManualVersionSpec || exactVersion(spec) || distTagPattern.MatchString(spec)
}

// VersionConfig is the parsed acp-versions.json. Specs holds the valid
// entries; Problems maps a kind to why its entry was rejected (the wrapper
// then stays as installed). Err is set when the whole file is unusable.
type VersionConfig struct {
	Path     string
	Specs    map[string]string
	Problems map[string]string
	Err      error
	Created  bool
	// Unknown lists entries naming agents the gateway does not manage, for a
	// startup warning (a typo would otherwise silently do nothing).
	Unknown []string
}

type versionFile struct {
	Comment string            `json:"_说明,omitempty"`
	Agents  map[string]string `json:"agents"`
}

const versionFileComment = "每个 Agent 填 latest（每次启动网关检查并升级到最新）、具体版本号如 0.118.1（固定该版本，必要时降级）或 manual（不自动更新）。修改后重启网关生效。"

// LoadVersionConfig reads dataDir/acp-versions.json, creating it with every
// managed agent on latest when it does not exist so the file is easy to find
// and edit. A malformed file must not silently fall back to auto-upgrading
// against a pin the user wrote, so Err makes every wrapper manual instead.
func LoadVersionConfig(dataDir string) VersionConfig {
	config := VersionConfig{
		Path:     filepath.Join(dataDir, VersionsFileName),
		Specs:    map[string]string{},
		Problems: map[string]string{},
	}
	raw, err := os.ReadFile(config.Path)
	if errors.Is(err, os.ErrNotExist) {
		file := versionFile{Comment: versionFileComment, Agents: map[string]string{}}
		for kind := range ManagedPackages {
			file.Agents[kind] = DefaultVersionSpec
			config.Specs[kind] = DefaultVersionSpec
		}
		data, _ := json.MarshalIndent(file, "", "  ")
		if mkErr := os.MkdirAll(dataDir, 0o755); mkErr == nil {
			if writeErr := os.WriteFile(config.Path, append(data, '\n'), 0o644); writeErr == nil {
				config.Created = true
			}
		}
		return config
	}
	if err != nil {
		config.Err = fmt.Errorf("读取 %s 失败：%v", config.Path, err)
		return config
	}
	var file versionFile
	if err := json.Unmarshal(raw, &file); err != nil {
		config.Err = fmt.Errorf("%s 格式错误：%v", config.Path, err)
		return config
	}
	for kind := range ManagedPackages {
		spec, ok := file.Agents[kind]
		spec = strings.TrimSpace(spec)
		switch {
		case !ok || spec == "":
			// 未列出的 Agent 沿用默认：跟随 latest。
			config.Specs[kind] = DefaultVersionSpec
		case ValidVersionSpec(spec):
			config.Specs[kind] = spec
		default:
			config.Problems[kind] = fmt.Sprintf("%s 中 %s 的版本 %q 无效，应为 latest、具体版本号或 manual", VersionsFileName, kind, spec)
		}
	}
	for kind := range file.Agents {
		if _, ok := ManagedPackages[kind]; !ok {
			config.Unknown = append(config.Unknown, kind)
		}
	}
	sort.Strings(config.Unknown)
	return config
}

// Apply hands kind's configured spec (or the reason it has none) to wrapper.
func (c VersionConfig) Apply(kind string, wrapper *ManagedWrapper) {
	if wrapper == nil {
		return
	}
	if c.Err != nil {
		wrapper.SetConfigError(c.Err.Error())
		return
	}
	if problem := c.Problems[kind]; problem != "" {
		wrapper.SetConfigError(problem)
		return
	}
	if spec := c.Specs[kind]; spec != "" {
		wrapper.SetSpec(spec)
	}
}
