// MobileEvents is the companion inbox feed (bridge/features/notifications/
// events.py port): a durable bounded event stream with one global cursor, a
// lightweight unread-pending layer whose lifetime is independent of the 200
// body entries, and per-provider read cursors. One feed serves every device;
// phones and push devices each keep their own derived cursor.
package notifications

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/atomicfile"
)

// mobileProviderKinds are the built-in unread buckets shown before a provider
// emits an event. Other providers are added from the persisted feed itself.
func mobileProviderKinds() [4]string {
	return [4]string{"codex", "claude", "deepseek", "zcode"}
}

const mobileEventLimit = 200

// MobileEvent is one inbox entry (events.py append's shape, persisted).
type MobileEvent struct {
	ID        string  `json:"id"`
	Sequence  int64   `json:"sequence"`
	ThreadID  string  `json:"threadId"`
	Host      string  `json:"host"`
	Trace     string  `json:"trace"`
	Kind      string  `json:"kind"` // attention | completion | request | state
	Title     string  `json:"title"`
	Body      string  `json:"body"`
	CreatedAt float64 `json:"createdAt"`
	Phase     string  `json:"phase,omitempty"` // Live Activity state events only
}

// pendingMeta keeps unread counting independent of the bounded body history.
type pendingMeta struct {
	Sequence int64  `json:"sequence"`
	Host     string `json:"host"`
	ThreadID string `json:"threadId"`
	Kind     string `json:"kind"`
}

type mobileFeedState struct {
	StreamID string            `json:"streamId"`
	Cursor   int64             `json:"cursor"`
	Events   []*MobileEvent    `json:"events"`
	Pending  []pendingMeta     `json:"pending"`
	Seen     map[string]int64  `json:"seen"`
	Provider map[string]string `json:"provider,omitempty"` // threadId|host -> provider
}

// MobileSnapshot is read()'s response shape (HTTP layer copies it out).
type MobileSnapshot struct {
	StreamID string
	Cursor   int64
	Unread   map[string]int64
	Seen     map[string]int64
	Summary  []map[string]any
	Events   []*MobileEventView
}

// MobileEventView decorates a stored event with per-reader routing fields.
type MobileEventView struct {
	*MobileEvent
	Provider string `json:"provider"`
	ClientID string `json:"clientId"`
	Unread   bool   `json:"unread"`
	StreamID string `json:"streamId,omitempty"`
}

// MobileEvents is safe for concurrent use; Now is injectable for tests.
type MobileEvents struct {
	path string
	now  func() float64

	mu         sync.Mutex
	cond       *sync.Cond
	generation uint64
	closed     bool
	state      *mobileFeedState
	unwritten  *mobileFeedState // pending appends, invisible until the primary file commits
	backedUp   *mobileFeedState // last pending snapshot saved across restarts
}

// NewMobileEvents loads (or creates) <dataDir>/mobile-events.json.
func NewMobileEvents(dataDir string) *MobileEvents {
	feed := &MobileEvents{path: dataDir + string(os.PathSeparator) + "mobile-events.json",
		now: func() float64 { return float64(time.Now().UnixNano()) / 1e9 }, state: &mobileFeedState{
			StreamID: randomFeedID(), Cursor: 0, Events: []*MobileEvent{}, Seen: map[string]int64{}}}
	feed.cond = sync.NewCond(&feed.mu)
	feed.load()
	return feed
}

func randomFeedID() string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buffer)
}

func (f *MobileEvents) load() {
	stored, err := readMobileFeed(f.path)
	if err == nil {
		f.state = stored
	}
	pending, pendingErr := readMobileFeed(f.path + ".pending")
	if pendingErr != nil {
		if !os.IsNotExist(pendingErr) {
			log.Printf("手机收件箱待写快照读取失败: %v", pendingErr)
		}
		return
	}
	f.backedUp = pending
	if stored != nil && (pending.StreamID != stored.StreamID || pending.Cursor <= stored.Cursor) {
		f.clearBackupLocked()
		return
	}
	f.state.StreamID = pending.StreamID
	f.unwritten = pending
	if err := f.flushLocked(); err != nil {
		log.Printf("恢复手机收件箱待写快照失败: %v", err)
	}
}

func readMobileFeed(path string) (*mobileFeedState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var state mobileFeedState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	if state.StreamID == "" {
		return nil, errors.New("手机通知账本缺少 streamId")
	}
	if state.Events == nil {
		state.Events = []*MobileEvent{}
	}
	if state.Seen == nil {
		state.Seen = map[string]int64{}
	}
	// Rebuild the pending layer when an older file lacks it: unread counting
	// derives from events not yet covered by their client's read cursor.
	if state.Pending == nil {
		for _, event := range state.Events {
			if event.Sequence > state.Seen[providerOfState(&state, event)] {
				state.Pending = append(state.Pending, pendingMeta{Sequence: event.Sequence,
					Host: event.Host, ThreadID: event.ThreadID, Kind: event.Kind})
			}
		}
	}
	return &state, nil
}

func (f *MobileEvents) clearBackupLocked() {
	if f.backedUp == nil {
		return
	}
	if err := os.Remove(f.path + ".pending"); err != nil && !os.IsNotExist(err) {
		log.Printf("清理已入账的手机通知待写快照失败: %v", err)
		return
	}
	f.backedUp = nil
}

// Keep the original timestamp, ordering and provider while an append is pending.
// A separate snapshot can survive a restart when replacing the primary file fails.
func (f *MobileEvents) flushLocked() error {
	if f.unwritten == nil {
		return nil
	}
	if err := f.commitLocked(f.unwritten); err != nil {
		if f.backedUp != f.unwritten {
			if backupErr := writeMobileLedger(f.path+".pending", "手机通知待写快照", f.unwritten); backupErr != nil {
				return errors.Join(err, backupErr)
			}
			f.backedUp = f.unwritten
		}
		return err
	}
	f.unwritten = nil
	f.clearBackupLocked()
	return nil
}

func (f *MobileEvents) retryAppends() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.flushLocked(); err != nil {
		log.Printf("手机收件箱事件待重试: %v", err)
	}
}

func writeMobileLedger(path, name string, state any) error {
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("%s编码失败: %w", name, err)
	}
	if err := atomicfile.Write(path, append(raw, '\n')); err != nil {
		if atomicfile.IsRenameError(err) {
			return fmt.Errorf("%s替换失败: %w", name, err)
		}
		return fmt.Errorf("%s写入失败: %w", name, err)
	}
	return nil
}

func (f *MobileEvents) commitLocked(next *mobileFeedState) error {
	if err := writeMobileLedger(f.path, "手机通知", next); err != nil {
		return err
	}
	f.state = next
	f.changedLocked()
	return nil
}

// providerOfState maps an event to its provider: the recorded provider when
// the append site knew the agent, else the codex default (events.py's
// provider() with the desktop-instance vocabulary collapsed away).
func providerOfState(state *mobileFeedState, event *MobileEvent) string {
	if state.Provider != nil {
		if provider, ok := state.Provider[event.ThreadID+"|"+event.Host]; ok && provider != "" {
			return provider
		}
	}
	return "codex"
}

// ProviderOf is the lock-guarded form for callers outside the feed.
func (f *MobileEvents) ProviderOf(event *MobileEvent) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return providerOfState(f.state, event)
}

// clientOf mirrors events.py client(): the per-read-cursor bucket an event is
// counted under (same as the provider here; upstream separates desktop
// instances which this gateway does not have).
func (f *MobileEvents) clientOf(event *MobileEvent) string {
	return providerOfState(f.state, event)
}

// Version/Changed/Wait/Close implement the long-poll wakeup.
func (f *MobileEvents) Version() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.generation
}

func (f *MobileEvents) changedLocked() {
	f.generation++
	f.cond.Broadcast()
}

// Wait blocks until the feed's generation moves past version, the feed closes
// or the timeout elapses.
func (f *MobileEvents) Wait(version uint64, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.closed && f.generation == version {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return
		}
		waitCond(f.cond, remaining)
	}
}

func waitCond(cond *sync.Cond, d time.Duration) {
	timer := time.AfterFunc(d, func() {
		cond.L.Lock()
		cond.Broadcast()
		cond.L.Unlock()
	})
	defer timer.Stop()
	cond.Wait()
}

// Close wakes every waiter; further waits return immediately.
func (f *MobileEvents) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	f.changedLocked()
}

func (f *MobileEvents) Closed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// Append adds one event keyed by the delivery keys (sha256 of the sorted
// joined keys): a retry or a second channel delivering the same fact is
// idempotent. kind is attention | completion | request.
func (f *MobileEvents) Append(keys []string, threadID, host, title, body, kind, provider string) error {
	if len(keys) == 0 {
		return errors.New("通知投递键缺失")
	}
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	identity := sha256DigestString(sorted...)
	trace := ""
	if len(sorted[0]) >= 64 {
		trace = sorted[0][len(sorted[0])-64:][:16]
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	base := f.state
	if f.unwritten != nil {
		base = f.unwritten
	}
	for _, event := range base.Events {
		if event.ID == identity {
			return f.flushLocked()
		}
	}
	event := &MobileEvent{ID: identity, Sequence: base.Cursor + 1, ThreadID: threadID, Host: host,
		Trace: trace, Kind: kind, Title: title, Body: body, CreatedAt: f.now()}
	next := *base
	next.Cursor = event.Sequence
	next.Events = append(slices.Clip(next.Events), event)
	if len(next.Events) > mobileEventLimit {
		next.Events = next.Events[len(next.Events)-mobileEventLimit:]
	}
	next.Pending = append(slices.Clip(next.Pending), pendingMeta{Sequence: event.Sequence, Host: host,
		ThreadID: threadID, Kind: kind})
	if provider != "" {
		next.Provider = maps.Clone(next.Provider)
		if next.Provider == nil {
			next.Provider = map[string]string{}
		}
		next.Provider[threadID+"|"+host] = provider
	}
	previous := f.unwritten
	f.unwritten = &next
	err := f.flushLocked()
	var invalid *json.UnsupportedValueError
	if errors.As(err, &invalid) {
		f.unwritten = previous // An unencodable input cannot become retryable.
	}
	return err
}

func sha256DigestString(values ...string) string {
	sum := sha256.Sum256([]byte(joinLines(values)))
	return hex.EncodeToString(sum[:])
}

func joinLines(values []string) string {
	out := ""
	for index, value := range values {
		if index > 0 {
			out += "\n"
		}
		out += value
	}
	return out
}

// Acknowledge advances a provider's read cursor (provider "all" fans out to
// every known provider). Stale streams and cursors beyond the feed are
// rejected so an older phone cannot rewind what another device read.
func (f *MobileEvents) Acknowledge(provider, stream string, through int64) error {
	if through < 0 || (provider != "all" && !f.knownProvider(provider)) {
		return errors.New("通知已读参数无效")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if stream != f.state.StreamID || through > f.state.Cursor {
		return errors.New("通知状态已变化，请刷新后重试")
	}
	if err := f.flushLocked(); err != nil {
		return err
	}
	seen := maps.Clone(f.state.Seen)
	known := map[string]bool{}
	for _, name := range mobileProviderKinds() {
		known[name] = true
	}
	for _, event := range f.state.Pending {
		known[f.clientOf(&MobileEvent{ThreadID: event.ThreadID, Host: event.Host})] = true
	}
	for key := range seen {
		known[key] = true
	}
	var providers []string
	if provider == "all" {
		for key := range known {
			providers = append(providers, key)
		}
		sort.Strings(providers)
	} else if known[provider] {
		providers = []string{provider}
	}
	// all(): an empty provider set (or one already fully covered) is a no-op.
	covered := true
	for _, item := range providers {
		if through > seen[item] {
			covered = false
		}
	}
	if covered {
		return nil
	}
	for _, item := range providers {
		if through > seen[item] {
			seen[item] = through
		}
	}
	next := *f.state
	next.Seen = seen
	next.Pending = make([]pendingMeta, 0, len(f.state.Pending))
	for _, event := range f.state.Pending {
		if event.Sequence > seen[f.clientOf(&MobileEvent{ThreadID: event.ThreadID, Host: event.Host})] {
			next.Pending = append(next.Pending, event)
		}
	}
	return f.commitLocked(&next)
}

func (f *MobileEvents) knownProvider(provider string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.knownProviderLocked(provider)
}

func (f *MobileEvents) knownProviderLocked(provider string) bool {
	for _, name := range mobileProviderKinds() {
		if name == provider {
			return true
		}
	}
	for key := range f.state.Seen {
		if key == provider {
			return true
		}
	}
	for _, event := range f.state.Pending {
		if f.clientOf(&MobileEvent{ThreadID: event.ThreadID, Host: event.Host}) == provider {
			return true
		}
	}
	return false
}

// Checkpoint is the {streamId, cursor} pair embedded in list responses so any
// device can re-align without polling the feed first.
func (f *MobileEvents) Checkpoint() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return map[string]any{"streamId": f.state.StreamID, "cursor": f.state.Cursor}
}

// Read returns the snapshot for devices polling after `after`. allowed
// filters by per-thread notification policy; nil keeps everything. Even when
// `after` predates the bounded window (or the stream reset) the response still
// carries the most recent events so a reconnect can rebuild state.
func (f *MobileEvents) Read(after int64, allowed func(*MobileEvent) bool) *MobileSnapshot {
	if after < 0 {
		after = 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	unread := map[string]int64{}
	for _, name := range mobileProviderKinds() {
		unread[name] = 0
	}
	for _, event := range f.state.Pending {
		if allowed != nil && !allowed(&MobileEvent{ThreadID: event.ThreadID, Host: event.Host, Kind: event.Kind}) {
			continue
		}
		unread[f.clientOf(&MobileEvent{ThreadID: event.ThreadID, Host: event.Host})]++
	}
	summary := map[string]map[string]any{}
	events := []*MobileEventView{}
	for _, item := range f.state.Events {
		if allowed != nil && !allowed(item) {
			continue
		}
		provider := f.clientOf(item)
		view := &MobileEventView{MobileEvent: item, Provider: provider, ClientID: provider,
			Unread: item.Sequence > f.state.Seen[provider]}
		summary[provider] = map[string]any{"provider": provider, "kind": item.Kind, "sequence": item.Sequence}
		if item.Sequence > after {
			events = append(events, view)
		}
	}
	ordered := []map[string]any{}
	names := make([]string, 0, len(summary))
	for name := range summary {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ordered = append(ordered, summary[name])
	}
	seen := map[string]int64{}
	for key, value := range f.state.Seen {
		seen[key] = value
	}
	return &MobileSnapshot{StreamID: f.state.StreamID, Cursor: f.state.Cursor, Unread: unread,
		Seen: seen, Summary: ordered, Events: events}
}

// ReadJSON renders a snapshot in the HTTP response shape.
func MobileSnapshotJSON(snapshot *MobileSnapshot, enabled bool, clients []map[string]any) *orderedSnapshot {
	return &orderedSnapshot{snapshot: snapshot, Enabled: enabled, Clients: clients}
}

type orderedSnapshot struct {
	snapshot *MobileSnapshot
	Enabled  bool
	Clients  []map[string]any
}

// MarshalJSON keeps the upstream key order: streamId, cursor, unread, seen,
// summary, events, enabled, clients.
func (o *orderedSnapshot) MarshalJSON() ([]byte, error) {
	buffer := []byte("{")
	appendKey := func(key string, value any) error {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		keyJSON, _ := json.Marshal(key)
		buffer = append(buffer, append(append(keyJSON, ':'), encoded...)...)
		buffer = append(buffer, ',')
		return nil
	}
	if err := appendKey("streamId", o.snapshot.StreamID); err != nil {
		return nil, err
	}
	if err := appendKey("cursor", o.snapshot.Cursor); err != nil {
		return nil, err
	}
	if err := appendKey("unread", o.snapshot.Unread); err != nil {
		return nil, err
	}
	if err := appendKey("seen", o.snapshot.Seen); err != nil {
		return nil, err
	}
	if err := appendKey("summary", o.snapshot.Summary); err != nil {
		return nil, err
	}
	events := make([]*MobileEventView, 0, len(o.snapshot.Events))
	events = append(events, o.snapshot.Events...)
	if err := appendKey("events", events); err != nil {
		return nil, err
	}
	if err := appendKey("enabled", o.Enabled); err != nil {
		return nil, err
	}
	if err := appendKey("clients", o.Clients); err != nil {
		return nil, err
	}
	if len(buffer) > 1 {
		buffer = buffer[:len(buffer)-1]
	}
	return append(buffer, '}'), nil
}
