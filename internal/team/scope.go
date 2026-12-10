package team

// scope.go 是任务三要素（负责范围 ownedPaths / 禁改范围 forbiddenPaths /
// 完成条件 doneWhen）的规范化、入账与派发简报。它们让并行成员在动手前看到
// 彼此的边界，属于规划约束与展示事实：不做文件系统强制隔离（写锁与
// worktree 才负责隔离），也不代替测试或审查判定完成。

import (
	"fmt"
	"strings"
)

const (
	// taskScopeMaxPaths 限制每类路径条数，避免委派报文膨胀。
	taskScopeMaxPaths = 32
	// taskScopePathRunes 是单条路径的字符上限。
	taskScopePathRunes = 200
	// taskScopeDoneWhenRunes 是完成条件的字符上限。
	taskScopeDoneWhenRunes = 500
)

// normalizeScopePaths 校验并规范化仓库相对路径：去空白、去重保序；拒绝绝对
// 路径、.. 穿越与空条目。返回错误时调用方按参数错误拒绝，不静默丢弃约束。
func normalizeScopePaths(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if len(paths) > taskScopeMaxPaths {
		return nil, fmt.Errorf("路径范围最多 %d 条", taskScopeMaxPaths)
	}
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		path := strings.TrimSpace(raw)
		if path == "" {
			return nil, fmt.Errorf("路径范围不能包含空条目")
		}
		if len([]rune(path)) > taskScopePathRunes {
			return nil, fmt.Errorf("路径范围条目过长：%s", truncateRunes(path, 40))
		}
		if strings.HasPrefix(path, "/") || strings.Contains(path, "\\") {
			return nil, fmt.Errorf("路径范围必须是仓库相对路径：%s", path)
		}
		for _, segment := range strings.Split(path, "/") {
			if segment == ".." {
				return nil, fmt.Errorf("路径范围不能包含 ..：%s", path)
			}
		}
		if !containsString(out, path) {
			out = append(out, path)
		}
	}
	return out, nil
}

// normalizeDoneWhen 校验完成条件：去首尾空白并限长。
func normalizeDoneWhen(text string) (string, error) {
	text = strings.TrimSpace(text)
	if len([]rune(text)) > taskScopeDoneWhenRunes {
		return "", fmt.Errorf("完成条件最多 %d 字", taskScopeDoneWhenRunes)
	}
	return text, nil
}

// normalizeTaskScope 就地规范化任务三要素（计划与动作两条入口共用）。
func normalizeTaskScope(task *Task) error {
	owned, err := normalizeScopePaths(task.OwnedPaths)
	if err != nil {
		return fmt.Errorf("负责范围：%w", err)
	}
	forbidden, err := normalizeScopePaths(task.ForbiddenPaths)
	if err != nil {
		return fmt.Errorf("禁改范围：%w", err)
	}
	doneWhen, err := normalizeDoneWhen(task.DoneWhen)
	if err != nil {
		return err
	}
	task.OwnedPaths, task.ForbiddenPaths, task.DoneWhen = owned, forbidden, doneWhen
	return nil
}

// TaskScopeBriefing 生成派发文本里的任务边界段；三要素全空时返回空串。
// 明确写出「声明不是隔离证明」，防止成员把范围当成已授权的越界写许可。
func TaskScopeBriefing(task *Task) string {
	if task == nil || len(task.OwnedPaths) == 0 && len(task.ForbiddenPaths) == 0 && task.DoneWhen == "" {
		return ""
	}
	var builder strings.Builder
	builder.WriteString("[Task scope]\n")
	if len(task.OwnedPaths) > 0 {
		fmt.Fprintf(&builder, "负责路径（仓库相对）：%s\n", strings.Join(task.OwnedPaths, "、"))
	}
	if len(task.ForbiddenPaths) > 0 {
		fmt.Fprintf(&builder, "不得修改：%s\n", strings.Join(task.ForbiddenPaths, "、"))
	}
	if task.DoneWhen != "" {
		fmt.Fprintf(&builder, "完成条件：%s\n", task.DoneWhen)
	}
	builder.WriteString("以上是协作边界声明，不是文件系统隔离；越界需求先回报，不要直接改。\n")
	return builder.String()
}

// ForbiddenPathHits 返回任务实际编辑过、却落在禁改范围内的仓库相对路径
// （TouchedPaths 来自编辑工具活动，见 reducer.go mineActivitySummaries）。
// 三要素只是协作声明、不做文件系统隔离；这里补上事后核对，让越界写入
// 进入交付事实与任务卡，而不是只靠后续审查碰运气发现。禁改项按路径或
// 目录前缀匹配（"internal/x" 命中 "internal/x/a.go"），不支持通配符。
func ForbiddenPathHits(task *Task) []string {
	if task == nil || len(task.ForbiddenPaths) == 0 || task.ResultDetail == nil || len(task.ResultDetail.TouchedPaths) == 0 {
		return nil
	}
	var hits []string
	for _, touched := range task.ResultDetail.TouchedPaths {
		touched = cleanScopePath(touched)
		for _, forbidden := range task.ForbiddenPaths {
			forbidden = cleanScopePath(forbidden)
			if forbidden == "" || forbidden == "." {
				continue
			}
			if touched == forbidden || strings.HasPrefix(touched, forbidden+"/") {
				hits = append(hits, touched)
				break
			}
		}
	}
	return hits
}

func cleanScopePath(path string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(path), "./"), "/")
}

// forbiddenWriteNote 是越界写入的交付提示；未命中返回空串。
func forbiddenWriteNote(task *Task) string {
	hits := ForbiddenPathHits(task)
	if len(hits) == 0 {
		return ""
	}
	return fmt.Sprintf("注意：任务 %s 改动了禁改范围内的文件（%s），需核实这些改动是否应保留。", task.ID, truncateRunes(strings.Join(hits, "、"), 300))
}

// addTaskScopePayload 把三要素写入任务创建事实（journal 重建依赖它）。
func addTaskScopePayload(payload map[string]any, task *Task) {
	if task == nil {
		return
	}
	if len(task.OwnedPaths) > 0 {
		payload["ownedPaths"] = append([]string(nil), task.OwnedPaths...)
	}
	if len(task.ForbiddenPaths) > 0 {
		payload["forbiddenPaths"] = append([]string(nil), task.ForbiddenPaths...)
	}
	if task.DoneWhen != "" {
		payload["doneWhen"] = task.DoneWhen
	}
}
