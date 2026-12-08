package store

import (
	access "piped/internal/access"
	credentialsmodel "piped/internal/credentials/model"
	executionmodel "piped/internal/execution/model"
	hostsmodel "piped/internal/hosts/model"
	jobsmodel "piped/internal/jobs/model"
	notificationsmodel "piped/internal/notifications/model"
	pluginsmodel "piped/internal/plugins/model"
)

type User = access.User
type UserSettings = access.UserSettings
type APIKey = access.APIKey
type Actor = access.Actor
type Host = hostsmodel.Host
type Credential = credentialsmodel.Credential
type JobSchedule = jobsmodel.JobSchedule
type Job = jobsmodel.Job
type JobRunSummary = jobsmodel.JobRunSummary
type JobCopy = jobsmodel.JobCopy
type JobSecret = jobsmodel.JobSecret
type NotificationEndpoint = notificationsmodel.NotificationEndpoint
type NotificationSecret = notificationsmodel.NotificationSecret
type NotificationTarget = notificationsmodel.NotificationTarget
type Connection = executionmodel.Connection
type Run = executionmodel.Run
type RunHost = executionmodel.RunHost
type OutputChunk = executionmodel.OutputChunk
type RunAdmission = executionmodel.RunAdmission
type CreatedRun = executionmodel.CreatedRun
type ExistingRun = executionmodel.ExistingRun
type PluginConfiguration = pluginsmodel.PluginConfiguration
type PluginSecrets = pluginsmodel.PluginSecrets
type PluginSecretChange = pluginsmodel.PluginSecretChange
type PluginSchedule = pluginsmodel.PluginSchedule
type PluginActionReport = pluginsmodel.PluginActionReport
type PluginReportOptions = pluginsmodel.PluginReportOptions
type PluginHost = pluginsmodel.PluginHost
type PluginHostResult = pluginsmodel.PluginHostResult

type PluginConnectionSnapshot = pluginsmodel.PluginConnectionSnapshot

type Account = access.Account
