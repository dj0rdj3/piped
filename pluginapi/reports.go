package pluginapi

// ActionReport contains host-recorded outcomes, including traps and timeouts.
// A pending delivery after a restart is unknown; it is never replayed.
type ActionReport struct {
	Action       string `json:"action"`
	TargetID     string `json:"target_id"`
	Version      int64  `json:"version"`
	State        string `json:"state"`
	StartedAt    int64  `json:"started_at"`
	FinishedAt   int64  `json:"finished_at"`
	Notification string `json:"notification"`
}

type ReportOptions struct {
	Action        string `json:"action"`
	TargetID      string `json:"target_id"`
	TargetVersion int64  `json:"target_version"`
	Version       int64  `json:"version"`
}

type NotificationChoice struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Version int64  `json:"version"`
}

func GetActionReport(action string) (ActionReport, error) {
	var value ActionReport
	err := Call("actions.status", ReportOptions{Action: action}, &value)
	return value, err
}

func ConfigureActionReport(options ReportOptions) (ActionReport, error) {
	var value ActionReport
	err := Call("actions.configure", options, &value)
	return value, err
}

// ListNotificationTargets returns public choices, never endpoints or secrets.
func ListNotificationTargets() ([]NotificationChoice, error) {
	var value []NotificationChoice
	err := Call("notifications.list", struct{}{}, &value)
	return value, err
}
