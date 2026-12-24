// Package timeline is the Go port of bridge/timeline.py: bounded phone
// projections of desktop agent state. Cursor semantics, row key derivation,
// page budgets and the version window replicate the Python implementation
// exactly; conformance is enforced by byte-comparing replayed scenarios
// against the Python oracle's golden output (scenario_test.go).
package timeline

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

const (
	PageBytes        = 192 * 1024
	TextPreview      = 8000
	DetailChars      = 16000
	activityPreview  = 180
	reasoningPreview = 600
	maxPageLimit     = 100
	versionWindow    = 16
	changesMaxRows   = 100
	deltaMaxAppend   = 4000
	errStaleCursor   = "这条内容已更新，请重新打开聊天"
)

// rowWhitelist is copied from the source message in this order.
var rowWhitelist = [...]string{
	"role", "kind", "toolKind", "status", "title", "phase", "requestId",
	"subagentId", "subagentType", "subagentDescription", "subagentPrompt", "stopReason",
	"backgroundTask", "backgroundTaskSummary", "backgroundTaskId", "workflow", "slashCommand", "syntheticInput", "steered", "compactionSource",
}

// rowFingerprint covers every view input a row's record derives from, in
// comparable form: raw scalars, or the compact encoding for composite JSON
// (length-prefixed strings and self-delimiting JSON keep the encoding
// collision-free). Equal fingerprints imply byte-identical records apart
// from `order`, which Update tracks separately; unequal fingerprints merely
// force a rebuild, so the encoding may be conservative but is never lossy.
type rowFingerprint struct {
	body        string // key, whitelist fields, entries, attachments, turnStatus, editable/forkable inputs
	textKind    byte   // 's' raw string (textValue), 'o' composite (textValue holds its encoding)
	textValue   string
	outputKind  byte // 's' non-empty string output (outputValue), 'z' nothing appended
	outputValue string
}

type row struct {
	obj     *jsoncompat.Object
	enc     []byte // encoded(row), cached: page budget cost and change digests
	digest  [32]byte
	key     string
	version string
	text    string // details[key]: the untruncated text
	order   int    // order value currently encoded into enc
	fp      rowFingerprint

	prevText    string // same key in the previous generation ("" when new)
	prevVersion string // same key in the previous generation ("" when new)
	prevOrder   int    // same key in the previous generation (0 when new)
	appendText  string // pure-append tail vs the previous generation ("" when none)
}

// Timeline mirrors bridge.timeline.Timeline. sequence is kept as the original
// number lexeme so serialization and map keys match Python's int handling.
type Timeline struct {
	epoch        string
	sequence     string
	prevSequence string // sequence of the previous generation; the delta anchor
	orderOrigin  int
	rows         []*row
	prevRows     map[string]*row // previous generation rows, by key: reuse source
	positions    map[string]int
	details      map[string]string
	versionKeys  []string // insertion order of versions
	versions     map[string]map[string][32]byte
	meta         *jsoncompat.Object
	newEpoch     func() string
	// userIndex caches the role=user row summaries, keyed by the sequence
	// they were built from, so per-request meta annotation stays cheap.
	userIndex    *jsoncompat.Array
	userIndexSeq string
}

// New creates a Timeline. epochFn supplies uuid4-hex epochs; inject a
// deterministic source in tests.
func New(epochFn func() string) *Timeline {
	if epochFn == nil {
		epochFn = randomEpoch
	}
	return &Timeline{
		epoch:     epochFn(),
		sequence:  "-1",
		positions: map[string]int{},
		details:   map[string]string{},
		versions:  map[string]map[string][32]byte{},
		meta:      jsoncompat.NewObject(),
		newEpoch:  epochFn,
	}
}

func randomEpoch() string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buffer)
}

func hash24(value any) string {
	sum := sha256.Sum256(jsoncompat.EncodeCompact(value))
	return hex.EncodeToString(sum[:])[:24]
}

func hash24Text(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:24]
}

// runeLen mirrors Python len() on strings (code points, not bytes).
func runeLen(s string) int { return utf8.RuneCountInString(s) }

// runeSlice mirrors Python s[start:end] for non-negative bounds.
func runeSlice(s string, start, end int) string {
	var builder strings.Builder
	count := 0
	for _, r := range s {
		if count >= end {
			break
		}
		if count >= start {
			builder.WriteRune(r)
		}
		count++
	}
	return builder.String()
}

func clamp(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

// Update rebuilds the projection from a normalized view. Rows whose view
// inputs are unchanged since the previous generation reuse the previous
// encoded record wholesale (Update Append fast path), so a streaming append
// to the last row only rebuilds that row.
func (t *Timeline) Update(view *jsoncompat.Object) {
	// Timeline owns every value it retains: each record clones exactly the
	// view values it stores, so callers are free to reuse or mutate their
	// live view after this method returns.
	sequence, _ := view.MustGet("sequence").(json.Number)
	lexeme := sequence.String()
	if lexeme == t.sequence {
		return
	}
	previousSequence := t.sequence
	activation := map[string]bool{}
	if ids, ok := view.MustGet("goalActivationIds").(*jsoncompat.Array); ok {
		for _, item := range ids.Items {
			if id, ok := item.(string); ok {
				activation[id] = true
			}
		}
	}
	var body strings.Builder
	rows := []*row{}
	details := map[string]string{}
	turns, _ := view.MustGet("turns").(*jsoncompat.Array)
	if turns != nil {
		for _, turnValue := range turns.Items {
			turn, _ := turnValue.(*jsoncompat.Object)
			if turn == nil {
				continue
			}
			turnID := turn.MustGet("id")
			messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
			if messages == nil {
				messages = &jsoncompat.Array{}
			}
			occurrences := map[string]int{}
			firstUser := -1
			for index, messageValue := range messages.Items {
				message, _ := messageValue.(*jsoncompat.Object)
				if message == nil {
					continue
				}
				if role, _ := message.MustGet("role").(string); role == "user" {
					firstUser = index
					break
				}
			}
			for index, messageValue := range messages.Items {
				message, _ := messageValue.(*jsoncompat.Object)
				if message == nil {
					continue
				}
				if requestID, ok := message.MustGet("requestId").(string); ok &&
					requestID != "" && activation[requestID] {
					continue
				}
				identity := &jsoncompat.Array{Items: []any{
					turnID, message.MustGet("id"), message.MustGet("kind")}}
				base := hash24(identity)
				ordinal := occurrences[base]
				occurrences[base] = ordinal + 1
				key := base + "-" + strconv.Itoa(ordinal)
				textKind, textValue := fingerprintTextValue(message.MustGet("text"))
				outputKind, outputValue := fingerprintOutputValue(message.MustGet("output"))
				fp := rowFingerprint{body: fingerprintBody(&body, key, turn, message, index == firstUser),
					textKind: textKind, textValue: textValue,
					outputKind: outputKind, outputValue: outputValue}
				// Identical inputs since the previous generation: reuse the
				// encoded row wholesale — the derived text is equal too.
				if prev := t.prevRows[key]; prev != nil && prev.fp == fp {
					rows = append(rows, &row{obj: prev.obj, enc: prev.enc, digest: prev.digest,
						key: key, version: prev.version, text: prev.text, order: prev.order, fp: fp,
						prevText: prev.text, prevVersion: prev.version})
					details[key] = prev.text
					continue
				}
				text := textValue
				if outputKind == 's' {
					if text != "" {
						text += "\n\n"
					}
					text += outputValue
				}
				role, _ := message.MustGet("role").(string)
				if role == "assistant" {
					text = textutil.StripLeadingModeMarker(text)
					// A reply block that was only the leaked marker has
					// nothing to show; attachments still keep the row.
					if text == "" && !jsoncompat.Truthy(message.MustGet("attachments")) && textValue != "" {
						continue
					}
				}
				activity := role == "activity"
				version := hash24Text(text)
				record := jsoncompat.NewObject()
				for _, field := range rowWhitelist {
					if value, ok := message.Get(field); ok {
						record.Set(field, jsoncompat.Clone(value))
					}
				}
				if entries, ok := message.Get("entries"); ok && jsoncompat.Truthy(entries) {
					record.Set("entries", jsoncompat.Clone(entries))
				}
				record.Set("key", key)
				record.Set("turnId", jsoncompat.Clone(turnID))
				record.Set("order", jsoncompat.Num(len(rows)))
				record.Set("version", version)
				kind := message.MustGet("kind")
				reasoning := activity && (kind == "reasoning" || kind == "agentThought")
				previewLimit := TextPreview
				if activity {
					previewLimit = activityPreview
				}
				if reasoning {
					// 三行缩略预览需要足够的初始文本；180 字符在宽屏下经常只有两行，
					// 展开读取全文后再收起才会变成三行，造成同一种收起态前后不一致。
					previewLimit = reasoningPreview
				}
				record.Set("text", runeSlice(text, 0, previewLimit))
				truncated := (activity && text != "") || runeLen(text) > TextPreview
				if reasoning {
					truncated = strings.TrimSpace(text) != "" && runeLen(text) > previewLimit
				}
				record.Set("truncated", truncated)
				record.Set("turnStatus", jsoncompat.Clone(turn.MustGet("status")))
				record.Set("editable", jsoncompat.Clone(editableValue(turn, index == firstUser, message)))
				record.Set("forkable", jsoncompat.Clone(forkableValue(turn, message)))
				if attachments, ok := message.Get("attachments"); ok && jsoncompat.Truthy(attachments) {
					if source, ok := attachments.(*jsoncompat.Array); ok {
						converted := &jsoncompat.Array{}
						limit := len(source.Items)
						if limit > 20 {
							limit = 20
						}
						for _, item := range source.Items[:limit] {
							attachment, _ := item.(*jsoncompat.Object)
							if attachment == nil {
								continue
							}
							entry := jsoncompat.NewObject()
							for _, field := range [...]string{"type", "name", "path"} {
								if value, ok := attachment.Get(field); ok {
									entry.Set(field, runeSlice(jsoncompat.PyStr(value), 0, 300))
								}
							}
							converted.Items = append(converted.Items, entry)
						}
						record.Set("attachments", converted)
					}
				}
				// Structured per-file results (httpd/changes.go annotation,
				// acpview diff blocks): bounded passthrough so the phone can
				// render per-round file cards. Only messages carrying the
				// fields change shape; golden scenarios never set them.
				if value, ok := message.Get("exitCode"); ok {
					record.Set("exitCode", jsoncompat.Clone(value))
				}
				if value, ok := message.Get("changes"); ok {
					if source, ok := value.(*jsoncompat.Array); ok {
						if converted := boundedChanges(source); converted != nil {
							record.Set("changes", converted)
						}
					}
				}
				next := &row{obj: record, key: key, version: version, text: text, fp: fp}
				if prev := t.prevRows[key]; prev != nil {
					next.prevText, next.prevVersion, next.prevOrder = prev.text, prev.version, prev.order
					next.appendText = appendDelta(prev, text, version, truncated, activity, fp.body)
				}
				rows = append(rows, next)
				details[key] = text
			}
			if failure, ok := turn.Get("error"); ok && jsoncompat.Truthy(failure) {
				text, isString := failure.(string)
				if !isString {
					text = string(jsoncompat.EncodePythonDefault(failure))
				}
				errorIdentity := &jsoncompat.Array{Items: []any{turnID, "error"}}
				key := hash24(errorIdentity) + "-error"
				version := hash24Text(text)
				fp := rowFingerprint{body: fingerprintErrorBody(&body, key, failure),
					textKind: 's', textValue: text}
				if prev := t.prevRows[key]; prev != nil && prev.fp == fp {
					rows = append(rows, &row{obj: prev.obj, enc: prev.enc, digest: prev.digest,
						key: key, version: prev.version, text: prev.text, order: prev.order, fp: fp,
						prevText: prev.text, prevVersion: prev.version})
					details[key] = prev.text
				} else {
					record := jsoncompat.NewObject()
					record.Set("key", key)
					record.Set("turnId", jsoncompat.Clone(turnID))
					record.Set("order", jsoncompat.Num(len(rows)))
					record.Set("role", "error")
					record.Set("text", runeSlice(text, 0, TextPreview))
					record.Set("truncated", runeLen(text) > TextPreview)
					record.Set("version", version)
					next := &row{obj: record, key: key, version: version, text: text, fp: fp}
					if prev := t.prevRows[key]; prev != nil {
						next.prevText, next.prevVersion, next.prevOrder = prev.text, prev.version, prev.order
						next.appendText = appendDelta(prev, text, version,
							runeLen(text) > TextPreview, false, fp.body)
					}
					rows = append(rows, next)
					details[key] = text
				}
			}
		}
	}

	oldKeys := make([]string, len(t.rows))
	for index, record := range t.rows {
		oldKeys[index] = record.key
	}
	newKeys := make([]string, len(rows))
	for index, record := range rows {
		newKeys[index] = record.key
	}
	first := 0
	if len(oldKeys) > 0 {
		for index, key := range newKeys {
			if key == oldKeys[0] {
				first = index
				break
			}
		}
		matches := first+len(oldKeys) <= len(newKeys)
		if matches {
			for index, key := range oldKeys {
				if newKeys[first+index] != key {
					matches = false
					break
				}
			}
		}
		if !matches {
			// Source history was replaced or reordered: invalidate all cursors
			// and the delta anchor (clients re-sync through a reset page).
			t.epoch = t.newEpoch()
			t.versionKeys = nil
			t.versions = map[string]map[string][32]byte{}
			t.orderOrigin = 0
			t.prevSequence = ""
		} else {
			// Prepending saved turns preserves existing row keys and cursors.
			t.orderOrigin -= first
		}
	}
	for index, record := range rows {
		order := t.orderOrigin + index
		// A pending append dies when the row's order moved since the
		// previous generation: the client would patch a row at an order the
		// changes frame re-renders anyway.
		if record.appendText != "" && order != record.prevOrder {
			record.appendText = ""
		}
		if record.enc != nil && record.order == order {
			continue
		}
		record.obj.Set("order", jsoncompat.Num(order))
		record.enc = jsoncompat.EncodeCompact(record.obj)
		record.digest = sha256.Sum256(record.enc)
		record.order = order
	}

	t.sequence = lexeme
	t.rows = rows
	t.details = details
	t.positions = make(map[string]int, len(rows))
	for index, record := range rows {
		t.positions[record.key] = index
	}
	meta := jsoncompat.NewObject()
	for _, key := range view.Keys() {
		if key == "turns" {
			continue
		}
		value, _ := view.Get(key)
		meta.Set(key, jsoncompat.Clone(value))
	}
	meta.Set("latestUserTurnId", jsoncompat.Clone(latestUserTurnID(turns, activation)))
	t.meta = meta
	digests := make(map[string][32]byte, len(rows))
	for _, record := range rows {
		digests[record.key] = record.digest
	}
	if _, exists := t.versions[lexeme]; !exists {
		t.versionKeys = append(t.versionKeys, lexeme)
	}
	t.versions[lexeme] = digests
	for len(t.versionKeys) > versionWindow {
		delete(t.versions, t.versionKeys[0])
		t.versionKeys = t.versionKeys[1:]
	}
	prevRows := make(map[string]*row, len(rows))
	for _, record := range rows {
		prevRows[record.key] = record
	}
	t.prevRows = prevRows
	t.prevSequence = previousSequence
}

// fingerprintTextValue reduces a raw message text value to comparable form:
// strings travel raw ("" also covers a missing field — the record cannot
// tell them apart), composites keep their encoding (conservative).
func fingerprintTextValue(raw any) (byte, string) {
	if text, ok := raw.(string); ok {
		return 's', text
	}
	if raw == nil {
		return 's', ""
	}
	return 'o', string(jsoncompat.EncodeCompact(raw))
}

// fingerprintOutputValue reduces the output field: only a non-empty string
// ever reaches the derived text, everything else collapses to one token.
func fingerprintOutputValue(raw any) (byte, string) {
	if output, ok := raw.(string); ok && output != "" {
		return 's', output
	}
	return 'z', ""
}

// fingerprintBody renders every record input apart from the text into one
// comparable string: whitelist fields, entries, raw attachments (the record
// derives its converted form from them), turnStatus, and the editable/
// forkable inputs. Slot tags plus length-prefixed strings and self-delimiting
// JSON keep the encoding collision-free.
func fingerprintBody(body *strings.Builder, key string, turn *jsoncompat.Object,
	message *jsoncompat.Object, firstUser bool) string {
	body.Reset()
	body.WriteString(key)
	writeScalar := func(value any) {
		switch v := value.(type) {
		case string:
			body.WriteString("s")
			body.WriteString(strconv.Itoa(len(v)))
			body.WriteString(":")
			body.WriteString(v)
		case json.Number:
			body.WriteString("d")
			body.WriteString(v.String())
		case bool:
			if v {
				body.WriteString("b1")
			} else {
				body.WriteString("b0")
			}
		case nil:
			body.WriteString("n")
		default:
			body.WriteString("o")
			body.Write(jsoncompat.EncodeCompact(value))
		}
	}
	for _, field := range rowWhitelist {
		if value, ok := message.Get(field); ok {
			body.WriteString("\x00w")
			writeScalar(value)
		} else {
			body.WriteString("\x00-")
		}
	}
	if entries, ok := message.Get("entries"); ok && jsoncompat.Truthy(entries) {
		body.WriteString("\x00e")
		body.Write(jsoncompat.EncodeCompact(entries))
	}
	if attachments, ok := message.Get("attachments"); ok && jsoncompat.Truthy(attachments) {
		if _, isArray := attachments.(*jsoncompat.Array); isArray {
			body.WriteString("\x00a")
			body.Write(jsoncompat.EncodeCompact(attachments))
		}
	}
	// Structured per-file results ride the fingerprint too: a later
	// tool_call_update that only adds diff blocks (or a command's final
	// exitCode) must invalidate row reuse, or the phone keeps stale enc.
	if value, ok := message.Get("exitCode"); ok {
		body.WriteString("\x00x")
		writeScalar(value)
	}
	if changes, ok := message.Get("changes"); ok && jsoncompat.Truthy(changes) {
		body.WriteString("\x00g")
		body.Write(jsoncompat.EncodeCompact(changes))
	}
	body.WriteString("\x00t")
	writeScalar(turn.MustGet("status"))
	actionable, ok := turn.Get("actionable")
	if !ok {
		actionable = true
	}
	body.WriteString("\x00c")
	writeScalar(actionable)
	if firstUser {
		body.WriteString("\x00f1")
	} else {
		body.WriteString("\x00f0")
	}
	return body.String()
}

// fingerprintErrorBody covers turn error rows: the key already pins turnID
// and the error identity; the failure value is the only remaining input.
func fingerprintErrorBody(body *strings.Builder, key string, failure any) string {
	body.Reset()
	body.WriteString(key)
	body.WriteString("\x00x")
	if text, ok := failure.(string); ok {
		body.WriteString("s")
		body.WriteString(strconv.Itoa(len(text)))
		body.WriteString(":")
		body.WriteString(text)
	} else {
		body.WriteString("o")
		body.Write(jsoncompat.EncodeCompact(failure))
	}
	return body.String()
}

// appendDelta reports the appended tail when current continues prev as pure
// text growth: identical record inputs apart from the text (bodies equal),
// the old text a strict prefix of the new one, neither side truncated by the
// preview budget, and the tail within deltaMaxAppend bytes.
func appendDelta(prev *row, text, version string, truncated, activity bool, fpBody string) string {
	if activity || truncated || version == prev.version || fpBody != prev.fp.body {
		return ""
	}
	if !strings.HasPrefix(text, prev.text) {
		return ""
	}
	growth := len(text) - len(prev.text)
	if growth <= 0 || growth > deltaMaxAppend {
		return ""
	}
	if runeLen(prev.text) > TextPreview {
		return ""
	}
	return text[len(text)-growth:]
}

// boundedChanges bounds one message's structured change entries for the row
// projection: at most 20 files, path capped at 300 chars, and each of
// oldText/newText (ACP blocks) and diff (codex unified text) capped at
// DetailChars with a truncated marker. Nil when nothing reviewable remains.
func boundedChanges(source *jsoncompat.Array) *jsoncompat.Array {
	limit := len(source.Items)
	if limit > 20 {
		limit = 20
	}
	converted := &jsoncompat.Array{}
	for _, item := range source.Items[:limit] {
		change, _ := item.(*jsoncompat.Object)
		if change == nil {
			continue
		}
		path, _ := change.MustGet("path").(string)
		if path == "" {
			continue
		}
		entry := jsoncompat.NewObject()
		entry.Set("path", runeSlice(path, 0, 300))
		for _, field := range [...]string{"oldText", "newText", "diff"} {
			value, ok := change.Get(field)
			if !ok {
				continue
			}
			text, isString := value.(string)
			if !isString {
				continue
			}
			entry.Set(field, runeSlice(text, 0, DetailChars))
			if runeLen(text) > DetailChars {
				entry.Set("truncated", true)
			}
		}
		converted.Items = append(converted.Items, entry)
	}
	if len(converted.Items) == 0 {
		return nil
	}
	return converted
}

// editableValue reproduces `turn.get('actionable', True) and message is
// first_user and message.get('kind') == 'userMessage'`, including Python's
// and-chain value semantics (a falsy actionable short-circuits to itself).
func editableValue(turn *jsoncompat.Object, isFirstUser bool, message *jsoncompat.Object) any {
	actionable, ok := turn.Get("actionable")
	if !ok {
		actionable = true
	}
	if !jsoncompat.Truthy(actionable) {
		return actionable
	}
	if !isFirstUser {
		return false
	}
	kind, _ := message.MustGet("kind").(string)
	return kind == "userMessage"
}

// forkableValue reproduces `turn.get('actionable', True) and role ==
// 'assistant' and phase != 'commentary' and turn.get('status') ==
// 'completed'`.
func forkableValue(turn *jsoncompat.Object, message *jsoncompat.Object) any {
	actionable, ok := turn.Get("actionable")
	if !ok {
		actionable = true
	}
	if !jsoncompat.Truthy(actionable) {
		return actionable
	}
	role, _ := message.MustGet("role").(string)
	if role != "assistant" {
		return false
	}
	if phase, _ := message.MustGet("phase").(string); phase == "commentary" {
		return false
	}
	status, _ := turn.MustGet("status").(string)
	return status == "completed"
}

func latestUserTurnID(turns *jsoncompat.Array, activation map[string]bool) any {
	if turns == nil {
		return nil
	}
	for i := len(turns.Items) - 1; i >= 0; i-- {
		turn, _ := turns.Items[i].(*jsoncompat.Object)
		if turn == nil {
			continue
		}
		messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
		if messages == nil {
			continue
		}
		for _, messageValue := range messages.Items {
			message, _ := messageValue.(*jsoncompat.Object)
			if message == nil {
				continue
			}
			role, _ := message.MustGet("role").(string)
			requestID, hasRequest := message.MustGet("requestId").(string)
			if role == "user" && (!hasRequest || requestID == "" || !activation[requestID]) {
				return turn.MustGet("id")
			}
		}
	}
	return nil
}

// Position resolves a cursor to its row index; false when unusable.
func (t *Timeline) Position(cursor string) (int, bool) { return t.position(cursor) }

// Row returns one projection row by cursor (epoch.key), cloned, for request
// validation such as message-action position and version checks.
func (t *Timeline) Row(cursor string) *jsoncompat.Object {
	index, ok := t.position(cursor)
	if !ok {
		return nil
	}
	object, _ := jsoncompat.Clone(t.rows[index].obj).(*jsoncompat.Object)
	return object
}

// Cursor builds an opaque cursor for a row key.
func (t *Timeline) Cursor(key string) string { return t.epoch + "." + key }

func (t *Timeline) position(cursor string) (int, bool) {
	epoch, key, _ := strings.Cut(cursor, ".")
	if epoch != t.epoch {
		return 0, false
	}
	index, ok := t.positions[key]
	return index, ok
}

// Page returns up to limit rows ending at the row before `before` (empty
// means the newest end), bounded by PAGE_BYTES.
func (t *Timeline) Page(limit int, before string) *jsoncompat.Object {
	end := len(t.rows)
	if before != "" {
		position, ok := t.position(before)
		if !ok {
			return t.withReset(t.Page(20, ""))
		}
		end = position
	}
	limit = clamp(limit, 1, maxPageLimit)
	start := end - limit
	if start < 0 {
		start = 0
	}
	window := t.rows[start:end]
	selected := []*row{}
	size := 0
	for i := len(window) - 1; i >= 0; i-- {
		cost := len(window[i].enc)
		if len(selected) > 0 && size+cost > PageBytes {
			break
		}
		selected = append(selected, window[i])
		size += cost
	}
	for i, j := 0, len(selected)-1; i < j; i, j = i+1, j-1 {
		selected[i], selected[j] = selected[j], selected[i]
	}
	startIndex := end - len(selected)
	result := jsoncompat.NewObject()
	result.Set("epoch", t.epoch)
	result.Set("sequence", json.Number(t.sequence))
	rowValues := &jsoncompat.Array{}
	for _, record := range selected {
		rowValues.Items = append(rowValues.Items, jsoncompat.Clone(record.obj))
	}
	result.Set("rows", rowValues)
	if len(selected) > 0 {
		result.Set("before", t.Cursor(selected[0].key))
	} else {
		result.Set("before", nil)
	}
	result.Set("hasMore", startIndex > 0 || jsoncompat.Truthy(t.meta.MustGet("savedHistoryMore")))
	result.Set("meta", jsoncompat.Clone(t.meta))
	return result
}

// Changes returns rows whose content digest moved between sequence `after`
// and the current one. Anything unresolvable falls back to a reset page.
func (t *Timeline) Changes(after, epoch, start string) *jsoncompat.Object {
	first := -1
	if start != "" {
		position, ok := t.position(start)
		if !ok {
			return t.withReset(t.Page(20, ""))
		}
		first = position
	}
	if epoch != t.epoch {
		return t.withReset(t.Page(20, ""))
	}
	previous, ok := t.versions[after]
	if !ok {
		return t.withReset(t.Page(20, ""))
	}
	current := t.versions[t.sequence]
	from := 0
	if first >= 0 {
		from = first
	}
	changed := &jsoncompat.Array{}
	size := 0
	for _, record := range t.rows[from:] {
		previousDigest, existed := previous[record.key]
		if !existed || previousDigest != current[record.key] {
			changed.Items = append(changed.Items, jsoncompat.Clone(record.obj))
			size += len(record.enc)
		}
	}
	if len(changed.Items) > changesMaxRows || size > PageBytes {
		return t.withReset(t.Page(20, ""))
	}
	result := jsoncompat.NewObject()
	result.Set("epoch", t.epoch)
	result.Set("sequence", json.Number(t.sequence))
	result.Set("rows", changed)
	result.Set("meta", jsoncompat.Clone(t.meta))
	return result
}

// Detail returns one DETAIL_CHARS chunk of a row's full text. A mismatched
// version forces the offset back to 0.
func (t *Timeline) Detail(cursor string, offset int, version any) (*jsoncompat.Object, error) {
	position, ok := t.position(cursor)
	if !ok {
		return nil, errors.New(errStaleCursor)
	}
	record := t.rows[position]
	text := t.details[record.key]
	if expected, ok := version.(string); ok && expected == record.version {
		offset = clamp(offset, 0, runeLen(text))
	} else {
		offset = 0
	}
	end := runeLen(text)
	if end > offset+DetailChars {
		end = offset + DetailChars
	}
	result := jsoncompat.NewObject()
	result.Set("key", record.key)
	result.Set("version", record.version)
	result.Set("text", runeSlice(text, offset, end))
	result.Set("offset", jsoncompat.Num(offset))
	if end < runeLen(text) {
		result.Set("next", jsoncompat.Num(end))
	} else {
		result.Set("next", nil)
	}
	return result, nil
}

// OfflineRow is the text-only projection of one saved row. It deliberately
// carries no attachments, request state, actions, or live capabilities.
type OfflineRow struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	TurnID  string `json:"turnId"`
	Role    string `json:"role"`
	Text    string `json:"text"`
}

// OfflineRows reads untruncated text from a caller-owned snapshot. The budget
// is checked before encoding the payload; callers also cap its encoded size.
func (t *Timeline) OfflineRows(maxRows, maxBytes, maxRowBytes int) ([]OfflineRow, bool) {
	rows := make([]OfflineRow, 0, min(maxRows, len(t.rows)))
	total := 0
	for _, record := range t.rows {
		if record.text == "" {
			continue
		}
		total += len(record.text)
		if len(rows) == maxRows || total > maxBytes || len(record.text) > maxRowBytes {
			return nil, false
		}
		role, _ := record.obj.MustGet("role").(string)
		turnID, _ := record.obj.MustGet("turnId").(string)
		rows = append(rows, OfflineRow{Key: record.key, Version: record.version, TurnID: turnID, Role: role, Text: record.text})
	}
	return rows, true
}

// State exposes internals used by the conformance scenarios only.
type State struct {
	Epoch    string
	Sequence string
	Versions int
	Rows     int
}

// MetaSnapshot returns a detached copy of the current projection metadata.
func (t *Timeline) MetaSnapshot() *jsoncompat.Object {
	return jsoncompat.Clone(t.meta).(*jsoncompat.Object)
}

// SetMeta updates one projection metadata field while retaining ownership of
// the value. Callers must serialize this operation with other Timeline calls.
func (t *Timeline) SetMeta(key string, value any) {
	t.meta.Set(key, jsoncompat.Clone(value))
}

// UserIndex lists every user-role row's key and text preview in timeline
// order. The chat screen's jump panel needs the complete prompt list while
// the loaded window only holds the newest rows; jumping to an unloaded key
// pages history until the node exists.
func (t *Timeline) UserIndex() *jsoncompat.Array {
	if t.userIndex != nil && t.userIndexSeq == t.sequence {
		return t.userIndex
	}
	index := &jsoncompat.Array{Items: []any{}}
	for _, record := range t.rows {
		if role, _ := record.obj.MustGet("role").(string); role != "user" {
			continue
		}
		entry := jsoncompat.NewObject()
		entry.Set("key", record.key)
		if text, _ := record.obj.MustGet("text").(string); text != "" {
			preview := previewRunes(text, 200)
			entry.Set("text", preview)
			if len(preview) < len(text) || record.obj.MustGet("truncated") == true {
				entry.Set("truncated", true)
			}
		}
		index.Items = append(index.Items, entry)
	}
	t.userIndex, t.userIndexSeq = index, t.sequence
	return index
}

func previewRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func (t *Timeline) State() State {
	return State{Epoch: t.epoch, Sequence: t.sequence,
		Versions: len(t.versionKeys), Rows: len(t.rows)}
}

func (t *Timeline) withReset(page *jsoncompat.Object) *jsoncompat.Object {
	result := jsoncompat.NewObject()
	for _, key := range page.Keys() {
		value, _ := page.Get(key)
		result.Set(key, jsoncompat.Clone(value))
	}
	result.Set("reset", true)
	return result
}
