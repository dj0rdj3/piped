package plugins

import (
	"context"
	"piped/internal/access"
	credentialmodel "piped/internal/credentials/model"
	notificationmodel "piped/internal/notifications/model"
	pluginmodel "piped/internal/plugins/model"
	"piped/internal/secrets"
	"time"
)

// Repository describes complete configuration, delegation, report and inventory
// operations. Each SQL implementation owns atomic fresh authority and versions;
// capability brokers never receive a SQL pool or a partial transaction.
type Repository interface {
	VerifyVault(ctx context.Context, v *secrets.Vault) error
	Credentials(ctx context.Context, actor access.Actor) ([]credentialmodel.Credential, error)
	NotificationTargets(ctx context.Context, actor access.Actor) ([]notificationmodel.NotificationTarget, error)
	LoadPluginConfigurations(ctx context.Context) ([]pluginmodel.PluginConfiguration, error)
	CreatePluginConfiguration(ctx context.Context, actor access.Actor, value pluginmodel.PluginConfiguration) error
	DeletePluginConfiguration(ctx context.Context, actor access.Actor, plugin, id string, requiredScopes []string) error
	ReconcilePluginHosts(ctx context.Context, actor access.Actor, plugin, source string, desired []pluginmodel.PluginHost, present []string, createOnly bool) (pluginmodel.PluginHostResult, error)
	MatchPluginHosts(ctx context.Context, actor access.Actor, plugin, source string, candidates []pluginmodel.PluginHost) ([]bool, error)
	PluginReport(ctx context.Context, actor access.Actor, id, optionsID, action string) (pluginmodel.PluginActionReport, error)
	SavePluginReport(ctx context.Context, actor access.Actor, id, hash string, input pluginmodel.PluginReportOptions) (pluginmodel.PluginActionReport, error)
	BeginPluginReport(ctx context.Context, actor access.Actor, id, optionsID, hash, action, runtimeID, attempt string) (*notificationmodel.NotificationTarget, error)
	FinishPluginReport(ctx context.Context, id, action, attempt, state, notification string) error
	FinishPluginNotification(ctx context.Context, id, action, attempt, state string) error
	PluginSchedule(ctx context.Context, actor access.Actor, id string) (pluginmodel.PluginSchedule, error)
	SavePluginSchedule(ctx context.Context, actor access.Actor, id, hash string, value pluginmodel.PluginSchedule, scopes []string) (pluginmodel.PluginSchedule, error)
	ClaimPluginSchedule(ctx context.Context, id, hash string, now time.Time) (access.Actor, error)
	PluginSecretMetadata(ctx context.Context, actor access.Actor, plugin string) (pluginmodel.PluginSecrets, error)
	SavePluginConnection(ctx context.Context, actor access.Actor, plugin string, version int64, changes []pluginmodel.PluginSecretChange, verification map[string]bool, requiredScopes []string) (pluginmodel.PluginSecrets, error)
	PluginSecret(ctx context.Context, actor access.Actor, plugin, name string) ([]byte, error)
	PluginSecretsSnapshot(ctx context.Context, actor access.Actor, plugin string, version int64) (map[string][]byte, error)
	PluginConnectionSnapshot(ctx context.Context, actor access.Actor, plugin string, version int64) (pluginmodel.PluginConnectionSnapshot, error)
	InheritPluginConnectionTrust(ctx context.Context, plugin string, verification map[string]bool) error
}
