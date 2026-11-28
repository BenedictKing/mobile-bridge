package store

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/google/uuid"
)

// Recover a known chat by its native filename when the index was rebuilt or
// the rollout was archived. Never accept a path supplied by an API client.
func (s *SessionStore) unindexedRollout(id string, indexed *jsoncompat.Object, allowSubagent bool, missing error) (*jsoncompat.Object, string, error) {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id {
		return nil, "", missing
	}
	root, err := os.OpenRoot(s.Home)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	name := "rollout-*-" + id + ".jsonl"
	var matched string
	for _, pattern := range []string{"sessions/*/*/*/" + name, "archived_sessions/" + name, "archived_sessions/*/*/*/" + name} {
		files, err := fs.Glob(root.FS(), pattern)
		if err != nil {
			return nil, "", err
		}
		for _, path := range files {
			if matched != "" {
				return nil, "", errors.New("找到多份相同 ID 的会话记录，无法确定历史来源")
			}
			matched = path
		}
	}
	if matched == "" {
		return nil, "", missing
	}
	path, err := filepath.EvalSymlinks(filepath.Join(s.Home, filepath.FromSlash(matched)))
	if err != nil {
		return nil, "", err
	}
	// Constrain to the history subdirectory itself, including symlink targets.
	area, _, _ := strings.Cut(matched, "/")
	areaPath, err := filepath.EvalSymlinks(filepath.Join(s.Home, area))
	if err != nil || !withinPath(areaPath, path) {
		return nil, "", errors.New("会话记录路径不在 Codex 数据目录中")
	}
	info, err := root.Stat(filepath.FromSlash(matched))
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", errors.New("会话记录不是可读取的文件")
	}
	f, err := root.Open(filepath.FromSlash(matched))
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	line, err := bufio.NewReader(io.LimitReader(f, 16<<20)).ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, "", err
	}
	raw, _ := jsoncompat.Unmarshal(line)
	header, _ := raw.(*jsoncompat.Object)
	if header == nil || header.MustGet("type") != "session_meta" {
		return nil, "", errors.New("无法核实历史记录的会话身份")
	}
	meta, _ := header.MustGet("payload").(*jsoncompat.Object)
	if meta == nil || meta.MustGet("id") != id {
		return nil, "", errors.New("历史记录与会话 ID 不匹配")
	}
	if !allowSubagent {
		if _, nested := meta.MustGet("source").(*jsoncompat.Object); nested {
			return nil, "", errors.New("不是用户会话")
		}
		if _, err := userFacingRow(meta); err != nil {
			return nil, "", err
		}
	}
	if indexed != nil {
		return indexed, path, nil
	}
	// Only retain the metadata needed to read history. session_meta can also
	// contain long instruction blocks unrelated to the conversation listing.
	row := jsoncompat.NewObject()
	for _, key := range []string{"id", "cwd", "title", "name", "model", "model_provider"} {
		if value, ok := meta.MustGet(key).(string); ok {
			row.Set(key, value)
		}
	}
	return row, path, nil
}
