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
)

// Recover a known chat by its native filename when the index was rebuilt or
// the rollout was archived. Never accept a path supplied by an API client.
func (s *SessionStore) unindexedRollout(id string, indexed *jsoncompat.Object, allowSubagent bool, missing error) (*jsoncompat.Object, string, error) {
	if !canonicalRolloutID(id) {
		return nil, "", missing
	}
	// Without an index, an original and a replacement are ambiguous.
	stem := "rollout-*-" + id
	names := []string{stem + ".jsonl", stem + "_????????-????-????-????-????????????.jsonl"}
	if indexed != nil {
		stored, _ := indexed.MustGet("rollout_path").(string)
		if revision, ok := replacementRolloutID(id, stored); ok {
			// An archived move may change the path, but never the selected revision.
			names = []string{stem + "_" + revision + ".jsonl"}
		}
	}
	f, path, err := s.openRolloutFile(names...)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", missing
	}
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
	for _, key := range []string{"id", "cwd", "title", "name", "model", "model_provider", "originator", "source", "thread_source"} {
		if value, ok := meta.MustGet(key).(string); ok {
			row.Set(key, value)
		}
	}
	return row, path, nil
}

func (s *SessionStore) openRolloutFile(names ...string) (*os.File, string, error) {
	root, err := os.OpenRoot(s.Home)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	var matched string
	for _, dir := range []string{"sessions/*/*/*/", "archived_sessions/", "archived_sessions/*/*/*/"} {
		for _, name := range names {
			files, err := fs.Glob(root.FS(), dir+name)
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
	}
	if matched == "" {
		return nil, "", os.ErrNotExist
	}
	path, err := filepath.EvalSymlinks(filepath.Join(s.Home, filepath.FromSlash(matched)))
	if err != nil {
		return nil, "", err
	}
	area, relative, _ := strings.Cut(matched, "/")
	areaPath, err := filepath.EvalSymlinks(filepath.Join(s.Home, area))
	if err != nil || !withinPath(areaPath, path) {
		return nil, "", errors.New("会话记录路径不在 Codex 数据目录中")
	}
	dir, err := root.OpenRoot(area)
	if err != nil {
		return nil, "", err
	}
	defer dir.Close()
	file, err := dir.Open(filepath.FromSlash(relative))
	if err != nil {
		return nil, "", err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, "", errors.New("会话记录不是可读取的文件")
	}
	return file, path, nil
}
