package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/command"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/google/uuid"
)

// Accepted desktop submissions no longer appear in the gateway's own queue.
func (c *cliRuntime) checkNativeQueue(id string) error {
	page, err := c.lifecycleRequest("thread/queue/list", object(map[string]any{"threadId": id, "limit": 1}))
	return checkNativeQueuePage(page, err)
}

// CheckSavedQueue checks for messages owned by another client without resuming it.
func (b *Bridge) CheckSavedQueue(id string) error {
	return b.runtimeOperation(b.Home, func(request func(string, any) (*jsoncompat.Object, error)) error {
		return checkNativeQueuePage(request("thread/queue/list", map[string]any{"threadId": id, "limit": 1}))
	})
}

func checkNativeQueuePage(page *jsoncompat.Object, err error) error {
	if err != nil {
		return err
	}
	rows := cliArray(page.MustGet("data"))
	if rows == nil {
		return errors.New("无法确认 Codex 原生队列状态")
	}
	if len(rows.Items) > 0 || cliText(page.MustGet("nextCursor")) != "" {
		return errors.New("Codex 原生队列还有待发送消息，请先在原聊天中处理")
	}
	return nil
}

func addAppServerFileReferences(request, turnContext *jsoncompat.Object) {
	if turnContext == nil {
		return
	}
	files := cliArray(turnContext.MustGet("fileAttachments"))
	if files == nil || len(files.Items) == 0 {
		return
	}
	lines := []string{"# Files mentioned by the user:"}
	for _, raw := range files.Items {
		if file, ok := raw.(*jsoncompat.Object); ok {
			lines = append(lines, "- "+cliText(file.MustGet("path")))
		}
	}
	input := cliArray(request.MustGet("input"))
	input.Items = append([]any{object(map[string]any{"type": "text", "text": strings.Join(lines, "\n")})}, input.Items...)
}

// QueueDesktopInput uses the shared Codex queue. Only the process already
// owning the thread consumes the message; this helper never resumes it.
func (b *Bridge) QueueDesktopInput(id, submissionID, text, mode, workMode string, skills []SkillInput, files []AttachmentInput) (*jsoncompat.Object, error) {
	if _, err := uuid.Parse(id); err != nil || b.IsCLI(id) {
		return nil, command.Rejected(errors.New("此聊天不支持桌面队列"))
	}
	if _, err := uuid.Parse(submissionID); err != nil {
		return nil, command.Rejected(errors.New("消息标识无效"))
	}
	if (mode != "" && mode != "send" && mode != "queue") || (workMode != "" && workMode != "default") {
		return nil, command.Rejected(errors.New("桌面队列支持普通消息；此操作需要桌面实时连接"))
	}
	request, turnContext := b.turnStartPayload(id, submissionID, text, "", skills, files)
	addAppServerFileReferences(request, turnContext)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var queueID string
	attempted := false
	err := b.Catalog().withAppServer(ctx, b.Home, func(call func(string, any) (*jsoncompat.Object, error)) error {
		// Read capability before the mutation. Old servers and missing threads
		// reject here, so their failures can be retried without duplicating input.
		page, err := call("thread/queue/list", map[string]any{"threadId": id, "limit": 1})
		if err != nil {
			return err
		}
		if _, ok := page.MustGet("data").(*jsoncompat.Array); !ok {
			return errors.New("当前 Codex 版本未返回原生队列，请检查桌面实时连接")
		}
		attempted = true
		receipt, err := call("thread/queue/add", json.RawMessage(jsoncompat.EncodeCompact(request)))
		if err != nil {
			return err
		}
		item, _ := receipt.MustGet("queuedSubmission").(*jsoncompat.Object)
		if item != nil && item.MustGet("clientUserMessageId") == submissionID {
			queueID = cliText(item.MustGet("id"))
		}
		if queueID == "" {
			return errors.New("Codex 原生队列回执未匹配该消息")
		}
		return nil
	})
	if err != nil {
		var rpc *appServerError
		if !attempted || (errors.As(err, &rpc) && (rpc.code == -32602 || rpc.code == -32601)) {
			return nil, command.Rejected(fmt.Errorf("桌面队列未受理消息：%w", err))
		}
		return nil, fmt.Errorf("桌面队列结果待确认，请检查原聊天：%w", err)
	}
	return object(map[string]any{"id": submissionID, "status": "accepted", "desktopQueueId": queueID}), nil
}
