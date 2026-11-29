// Result-visibility convention plumbing for the HTTP layer: the persisted
// switch lives in internal/conventions; this file turns it into prompt
// blocks so the send path (and any queue drain) can share one injection
// point.
package httpd

import (
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/conventions"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// nativeCompactionPrompt recognizes the exact slash command, including its
// optional instructions, without matching ordinary text such as /compactness.
func nativeCompactionPrompt(text string) bool {
	const command = "/compact"
	if !strings.HasPrefix(text, command) {
		return false
	}
	if len(text) == len(command) {
		return true
	}
	switch text[len(command)] {
	case ' ', '\t', '\r', '\n':
		return true
	default:
		return false
	}
}

// conventionExtras prepends the artifact-path convention text block to a
// turn's extra prompt blocks when the switch is on (nil wiring = off). The
// caller keeps the user's raw text as the leading prompt block, so the
// timeline's user row (BeginTurn) never shows the convention. Native
// compaction is the exception: Claude Code recognizes /compact only as a
// command prompt, and an added text block turns it into an ordinary message.
// Queue drains that bypass the send handler should route through here too so
// queued turns follow the same rule.
func (s *Server) conventionExtras(text string, extra []*jsoncompat.Object) []*jsoncompat.Object {
	if nativeCompactionPrompt(text) || s.Conventions == nil || !s.Conventions.ArtifactPaths() {
		return extra
	}
	block := jsoncompat.NewObject()
	block.Set("type", "text")
	block.Set("text", conventions.ArtifactPathHint)
	return append([]*jsoncompat.Object{block}, extra...)
}
