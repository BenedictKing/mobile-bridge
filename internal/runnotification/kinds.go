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
