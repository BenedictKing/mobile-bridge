// Package runnotification defines the durable notification categories emitted
// by Team Runs and consumed by notification delivery.
package runnotification

const (
	RunNotifyCompleted    = "completed"
	RunNotifyFailed       = "failed"
	RunNotifyCancelled    = "cancelled"
	RunNotifyStopped      = "stopped"
	RunNotifyWaitingInput = "waiting_input"
	RunNotifyStall        = "stall"
)

// Recurring 报告该类别是否随 Run 生命周期反复出现：waiting_input（一次 Run
// 可能多次停靠）与 stall（每段停滞各一次）每次都是新事实；终态四类每个 Run
// 只出现一次，投递方据此永久去重。
func Recurring(kind string) bool {
	return kind == RunNotifyWaitingInput || kind == RunNotifyStall
}
