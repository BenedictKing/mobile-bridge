// Package uploads stores immutable phone attachments under the gateway data
// directory. Metadata and path checks mirror bridge/uploads.py.
package uploads

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/artifacts"
	"github.com/BenedictKing/mobile-bridge/internal/atomicfile"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/google/uuid"
)

const (
	MaxFile  = 20 * 1024 * 1024
	MaxThumb = 1024 * 1024

	// Folder attachments: one dropped directory, stored with its structure.
	MaxFolder      = 100 * 1024 * 1024
	MaxFolderFiles = 20
	MaxFolderPath  = 1024
	MaxFolderDepth = 32

	// DefaultRetention is how long an unreferenced phone upload survives
	// before Collect removes it (Python's uploads.collect default of 7 days).
	DefaultRetention = 7 * 24 * time.Hour
)

var safeName = regexp.MustCompile(`^[^\\/\x00-\x1f\x7f]+$`)
var safeThread = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type Manager struct {
	Root string
	mu   sync.Mutex
}

func New(dataDir string) *Manager { return &Manager{Root: filepath.Join(dataDir, "uploads")} }

func validate(thread, id, name string) error {
	if !safeThread.MatchString(thread) {
		return errors.New("会话标识无效")
	}
	if _, err := uuid.Parse(id); err != nil {
		return errors.New("附件标识无效")
	}
	if name == "" || name == "." || name == ".." || len([]byte(name)) > 200 || !safeName.MatchString(name) {
		return errors.New("文件名无效")
	}
	return nil
}

func imageType(data []byte) string {
	switch {
	case len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(data) >= 3 && string(data[:3]) == "\xff\xd8\xff":
		return "image/jpeg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	default:
		return ""
	}
}

// imageSuffixes lists the extensions that already say what an image is; the
// first one is added when a name says something else.
var imageSuffixes = map[string][]string{
	"image/png":  {".png"},
	"image/jpeg": {".jpg", ".jpeg"},
	"image/gif":  {".gif"},
	"image/webp": {".webp"},
}

var reservedName = regexp.MustCompile(`(?i)^(?:con|prn|aux|nul|com[0-9]|lpt[0-9])(?:\.|$)`)

// diskName is the name an upload is stored under. Several agents are told
// nothing but the path, so it keeps the name the person knows the file by; only
// characters a file system or a quoted path cannot carry are replaced.
func diskName(name, mime string) string {
	clean := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	clean = strings.TrimRight(strings.TrimSpace(clean), " .")
	if clean == "" || reservedName.MatchString(clean) {
		clean = "_" + clean
	}
	if suffixes := imageSuffixes[mime]; len(suffixes) > 0 && !slices.Contains(suffixes, strings.ToLower(filepath.Ext(clean))) {
		clean += suffixes[0]
	}
	return clean
}

func (m *Manager) folder(thread, id string) string { return filepath.Join(m.Root, thread, id) }
func (m *Manager) metaPath(thread, id string) string {
	return filepath.Join(m.Root, thread, id+".json")
}

func (m *Manager) Put(thread, id, name string, data []byte) (*jsoncompat.Object, error) {
	if err := validate(thread, id, name); err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > MaxFile {
		return nil, errors.New("每个附件需为 1 字节至 20 MB")
	}
	digest := sha256.Sum256(data)
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, err := m.Get(thread, id); err == nil {
		if existing.MustGet("sha256") != hex.EncodeToString(digest[:]) || existing.MustGet("name") != name {
			return nil, errors.New("同一附件标识不能用于不同文件")
		}
		return public(existing), nil
	}
	dir := m.folder(thread, id)
	// A directory of its own keeps the name clear of the thumbnail beside it.
	path := filepath.Join(dir, "internal", "original", diskName(name, imageType(data)))
	if err := atomicfile.WriteWithParents(path, data); err != nil {
		return nil, err
	}
	row := jsoncompat.NewObject()
	row.Set("id", id)
	row.Set("name", name)
	row.Set("size", jsoncompat.Num(len(data)))
	row.Set("sha256", hex.EncodeToString(digest[:]))
	row.Set("createdAt", time.Now().Unix())
	row.Set("image", imageType(data))
	row.Set("localPath", path)
	if err := m.writeMeta(thread, id, row); err != nil {
		return nil, err
	}
	return public(row), nil
}

// PutFolderFile stores one file of a dropped folder under a single attachment
// id. The files land at internal/<name>/<rel>, and the attachment's localPath
// is that folder, so agents receive one directory path the way desktop apps
// pass a dragged folder. Re-sending identical content is idempotent.
func (m *Manager) PutFolderFile(thread, id, name, rel string, data []byte) (*jsoncompat.Object, error) {
	if err := validate(thread, id, name); err != nil {
		return nil, err
	}
	segments := strings.Split(rel, "/")
	if rel == "" || len([]byte(rel)) > MaxFolderPath || len(segments) > MaxFolderDepth {
		return nil, errors.New("文件夹内路径无效")
	}
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." || len([]byte(segment)) > 200 || !safeName.MatchString(segment) {
			return nil, errors.New("文件夹内路径无效")
		}
	}
	if len(data) > MaxFile {
		return nil, errors.New("文件夹中的每个文件不能超过 20 MB")
	}
	digest := sha256.Sum256(data)
	m.mu.Lock()
	defer m.mu.Unlock()
	root := filepath.Join(m.folder(thread, id), "internal", name)
	row, err := m.Get(thread, id)
	if err != nil {
		if _, statErr := os.Stat(m.metaPath(thread, id)); statErr == nil {
			return nil, err
		}
		row = jsoncompat.NewObject()
		row.Set("id", id)
		row.Set("name", name)
		row.Set("folder", true)
		row.Set("size", jsoncompat.Num(0))
		row.Set("files", jsoncompat.Num(0))
		row.Set("sha256", "")
		row.Set("createdAt", time.Now().Unix())
		row.Set("image", "")
		row.Set("localPath", root)
	} else if row.MustGet("folder") != true || row.MustGet("name") != name {
		return nil, errors.New("同一附件标识不能用于不同文件")
	}
	path := filepath.Join(root, filepath.FromSlash(rel))
	if !within(root, path) {
		return nil, errors.New("文件夹内路径无效")
	}
	if existing, readErr := os.ReadFile(path); readErr == nil {
		if sha256.Sum256(existing) != digest {
			return nil, errors.New("同一附件标识不能用于不同文件")
		}
		return public(row), nil
	}
	size, _ := numberValue(row.MustGet("size"))
	files, _ := numberValue(row.MustGet("files"))
	if files+1 > MaxFolderFiles {
		return nil, errors.New("文件夹最多包含 20 个文件")
	}
	if size+float64(len(data)) > MaxFolder {
		return nil, errors.New("文件夹总计不能超过 100 MB")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	if err := atomicfile.WriteWithParents(path, data); err != nil {
		return nil, errors.New("文件夹内路径无效")
	}
	row.Set("size", jsoncompat.Num(int(size)+len(data)))
	row.Set("files", jsoncompat.Num(int(files)+1))
	if err := m.writeMeta(thread, id, row); err != nil {
		return nil, err
	}
	return public(row), nil
}

func (m *Manager) Get(thread, id string) (*jsoncompat.Object, error) {
	if !safeThread.MatchString(thread) {
		return nil, errors.New("会话标识无效")
	}
	if _, err := uuid.Parse(id); err != nil {
		return nil, errors.New("附件标识无效")
	}
	raw, err := os.ReadFile(m.metaPath(thread, id))
	if err != nil {
		return nil, errors.New("附件已不可用，请重新上传")
	}
	value, err := jsoncompat.Unmarshal(raw)
	row, _ := value.(*jsoncompat.Object)
	if err != nil || row == nil {
		return nil, errors.New("附件已不可用，请重新上传")
	}
	path, _ := row.MustGet("localPath").(string)
	resolved, err := filepath.Abs(path)
	if err != nil || !within(filepath.Join(m.folder(thread, id), "internal"), resolved) {
		return nil, errors.New("附件路径无效")
	}
	if info, statErr := os.Stat(resolved); statErr != nil || (row.MustGet("folder") == true) != info.IsDir() || (!info.IsDir() && !info.Mode().IsRegular()) {
		return nil, errors.New("附件已不可用，请重新上传")
	}
	return row, nil
}

// Available returns the public rows of the given uploads that can still be
// sent, in the order asked for.
func (m *Manager) Available(thread string, ids []string) []*jsoncompat.Object {
	rows := []*jsoncompat.Object{}
	for _, id := range ids {
		if row, err := m.Get(thread, id); err == nil {
			rows = append(rows, public(row))
		}
	}
	return rows
}

// Adopt copies uploads of one chat into another that takes over its unsent
// draft, under the same ids. The copies start a new retention period; the
// originals stay until theirs ends. Uploads that are gone are left out, and
// repeating the call returns the copies already made.
func (m *Manager) Adopt(from, to string, ids []string) ([]*jsoncompat.Object, error) {
	if !safeThread.MatchString(from) || !safeThread.MatchString(to) || from == to {
		return nil, errors.New("会话标识无效")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := []*jsoncompat.Object{}
	for _, id := range ids {
		if row, err := m.Get(to, id); err == nil {
			rows = append(rows, public(row))
			continue
		}
		row, err := m.Get(from, id)
		if err != nil {
			continue
		}
		source, target := m.folder(from, id), m.folder(to, id)
		stored, _ := row.MustGet("localPath").(string)
		rel, err := filepath.Rel(source, stored)
		if err != nil {
			return nil, err
		}
		if err := copyTree(source, target); err != nil {
			return nil, err
		}
		row.Set("localPath", filepath.Join(target, rel))
		row.Set("createdAt", time.Now().Unix())
		if err := m.writeMeta(to, id, row); err != nil {
			return nil, err
		}
		rows = append(rows, public(row))
	}
	return rows, nil
}

func copyTree(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return atomicfile.WriteWithParents(filepath.Join(target, rel), data)
	})
}

func (m *Manager) Artifact(thread, digest string) (*jsoncompat.Object, error) {
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(digest) {
		return nil, errors.New("附件标识无效")
	}
	entries, err := os.ReadDir(filepath.Join(m.Root, thread))
	if err != nil {
		return nil, errors.New("附件不存在")
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		row, getErr := m.Get(thread, id)
		if getErr == nil && row.MustGet("sha256") == digest {
			return row, nil
		}
	}
	return nil, errors.New("附件不存在")
}

// ByPath maps resolved local paths to their public upload rows for one
// thread, so timeline attachment annotation can attach preview ids to images
// the phone originally uploaded (Python's uploads.by_path). Keys use the same
// Identity normalization as the annotation side, so symlinked prefixes
// (/var vs /private/var) still match.
func (m *Manager) ByPath(thread string, paths map[string]bool) map[string]*jsoncompat.Object {
	result := map[string]*jsoncompat.Object{}
	if len(paths) == 0 || !safeThread.MatchString(thread) {
		return result
	}
	entries, err := os.ReadDir(filepath.Join(m.Root, thread))
	if err != nil {
		return result
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		row, getErr := m.Get(thread, id)
		if getErr != nil {
			continue
		}
		localPath, _ := row.MustGet("localPath").(string)
		if !paths[artifacts.Identity(localPath)] {
			continue
		}
		result[artifacts.Identity(localPath)] = public(row)
	}
	return result
}

func (m *Manager) Preview(thread, id, variant string) (*jsoncompat.Object, string, error) {
	row, err := m.Get(thread, id)
	if err != nil {
		return nil, "", err
	}
	image, _ := row.MustGet("image").(string)
	if image == "" {
		return nil, "", errors.New("图片附件不存在")
	}
	if variant != "original" {
		if thumb, ok := row.Get("thumbPath"); ok {
			name, _ := thumb.(string)
			path := filepath.Join(m.folder(thread, id), "internal", name)
			if within(filepath.Join(m.folder(thread, id), "internal"), path) {
				if _, statErr := os.Stat(path); statErr == nil {
					result := jsoncompat.Clone(row).(*jsoncompat.Object)
					result.Set("previewPath", path)
					result.Set("previewMime", row.MustGet("thumbMime"))
					result.Set("previewSha256", row.MustGet("thumbSha256"))
					return result, "thumb", nil
				}
			}
		}
	}
	result := jsoncompat.Clone(row).(*jsoncompat.Object)
	result.Set("previewPath", row.MustGet("localPath"))
	result.Set("previewMime", image)
	result.Set("previewSha256", row.MustGet("sha256"))
	if variant == "original" {
		return result, "original", nil
	}
	return result, "fallback-original", nil
}

func (m *Manager) SetThumb(thread, id string, data []byte, width, height int) (*jsoncompat.Object, error) {
	if len(data) == 0 || len(data) > MaxThumb {
		return nil, errors.New("缩略图需为 1 字节至 1 MB")
	}
	if width < 1 || width > 8192 || height < 1 || height > 8192 {
		return nil, errors.New("缩略图尺寸无效")
	}
	row, err := m.Get(thread, id)
	if err != nil {
		return nil, err
	}
	if !jsoncompat.Truthy(row.MustGet("image")) {
		return nil, errors.New("只有图片附件可以生成缩略图")
	}
	mime := imageType(data)
	if mime != "image/png" && mime != "image/jpeg" && mime != "image/webp" {
		return nil, errors.New("缩略图格式无效")
	}
	ext := strings.TrimPrefix(mime, "image/")
	if ext == "jpeg" {
		ext = "jpg"
	}
	path := filepath.Join(m.folder(thread, id), "internal", "thumb."+ext)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	row.Set("thumb", mime)
	row.Set("thumbPath", filepath.Base(path))
	row.Set("thumbMime", mime)
	row.Set("thumbWidth", jsoncompat.Num(width))
	row.Set("thumbHeight", jsoncompat.Num(height))
	row.Set("thumbSha256", hex.EncodeToString(digest[:]))
	if err := m.writeMeta(thread, id, row); err != nil {
		return nil, err
	}
	return public(row), nil
}

func (m *Manager) writeMeta(thread, id string, row *jsoncompat.Object) error {
	return atomicfile.WriteWithParents(m.metaPath(thread, id), append(jsoncompat.EncodePythonIndent2(row), '\n'))
}

// Rebase re-anchors each attachment's absolute localPath under the current
// Root after the data directory has moved; Get rejects paths outside the
// attachment's own folder. Paths already under Root are left untouched, so
// repeated calls are no-ops. Returns how many metadata files were rewritten.
func (m *Manager) Rebase() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	threads, err := os.ReadDir(m.Root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	rebased := 0
	for _, thread := range threads {
		if !thread.IsDir() || !safeThread.MatchString(thread.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(m.Root, thread.Name()))
		if err != nil {
			return rebased, err
		}
		for _, entry := range entries {
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || entry.IsDir() {
				continue
			}
			if _, err := uuid.Parse(id); err != nil {
				continue
			}
			changed, err := m.rebaseMeta(thread.Name(), id)
			if err != nil {
				return rebased, err
			}
			if changed {
				rebased++
			}
		}
	}
	return rebased, nil
}

// rebaseMeta keeps the part of localPath after <thread>/<id>/internal/ and
// joins it onto this folder. Unreadable or unrecognized rows stay as they are
// for Get to reject as before.
func (m *Manager) rebaseMeta(thread, id string) (bool, error) {
	raw, err := os.ReadFile(m.metaPath(thread, id))
	if err != nil {
		return false, err
	}
	value, err := jsoncompat.Unmarshal(raw)
	row, _ := value.(*jsoncompat.Object)
	if err != nil || row == nil {
		return false, nil
	}
	stored, _ := row.MustGet("localPath").(string)
	internal := filepath.Join(m.folder(thread, id), "internal")
	if stored == "" || within(internal, stored) {
		return false, nil
	}
	marker := string(filepath.Separator) + filepath.Join(thread, id, "internal") + string(filepath.Separator)
	index := strings.LastIndex(stored, marker)
	if index < 0 {
		return false, nil
	}
	rebased := filepath.Join(internal, stored[index+len(marker):])
	if !within(internal, rebased) {
		return false, nil
	}
	row.Set("localPath", rebased)
	return true, m.writeMeta(thread, id, row)
}

// Collect removes uploads older than retention unless protected says a pending
// submission still needs them (Python's uploads.collect, keyed by thread and
// attachment id). Unreadable metadata is left alone, and a directory that
// cannot be removed keeps its metadata. It returns how many uploads went away.
func (m *Manager) Collect(retention time.Duration, protected func(thread, id string) bool, now time.Time) int {
	removed := 0
	m.mu.Lock()
	defer m.mu.Unlock()
	threads, err := os.ReadDir(m.Root)
	if err != nil {
		return 0
	}
	for _, thread := range threads {
		if !thread.IsDir() || !safeThread.MatchString(thread.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(m.Root, thread.Name()))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			id := uploadID(entry.Name())
			if id == "" || (protected != nil && protected(thread.Name(), id)) ||
				!expired(m.metaPath(thread.Name(), id), now.Add(-retention)) {
				continue
			}
			if err := os.RemoveAll(m.folder(thread.Name(), id)); err != nil {
				log.Printf("上传清理失败（thread=%s id=%s）: %v", thread.Name(), id, err)
				continue
			}
			if err := os.Remove(m.metaPath(thread.Name(), id)); err != nil && !os.IsNotExist(err) {
				log.Printf("上传清理失败（thread=%s id=%s）: %v", thread.Name(), id, err)
				continue
			}
			removed++
		}
		// rmdir only succeeds on an emptied thread directory; anything left
		// (protected uploads, unreadable rows, stray files) keeps it in place.
		_ = os.Remove(filepath.Join(m.Root, thread.Name()))
	}
	return removed
}

// uploadID returns the attachment id behind a metadata file name, or "" for
// anything else found in a thread directory.
func uploadID(name string) string {
	if !strings.HasSuffix(name, ".json") {
		return ""
	}
	id := strings.TrimSuffix(name, ".json")
	if _, err := uuid.Parse(id); err != nil {
		return ""
	}
	return id
}

// expired reports whether an upload was created before cutoff. A missing or
// damaged metadata row is never expired; a row without createdAt falls back to
// the file's modification time.
func expired(meta string, cutoff time.Time) bool {
	info, err := os.Stat(meta)
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(meta)
	if err != nil {
		return false
	}
	value, err := jsoncompat.Unmarshal(raw)
	row, _ := value.(*jsoncompat.Object)
	if err != nil || row == nil {
		return false
	}
	created := float64(info.ModTime().Unix())
	if stored, ok := row.Get("createdAt"); ok {
		if created, ok = numberValue(stored); !ok {
			return false
		}
	}
	return created <= float64(cutoff.Unix())
}

func numberValue(value any) (float64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseFloat(number.String(), 64)
		return parsed, err == nil
	case float64:
		return number, true
	case int64:
		return float64(number), true
	case int:
		return float64(number), true
	}
	return 0, false
}

func public(row *jsoncompat.Object) *jsoncompat.Object {
	result := jsoncompat.NewObject()
	for _, key := range []string{"id", "name", "size", "image", "thumb", "thumbWidth", "thumbHeight", "folder", "files"} {
		if value, ok := row.Get(key); ok {
			result.Set(key, value)
		}
	}
	return result
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
