package notifications

import (
	"context"
	"piped/internal/access"
	notificationmodel "piped/internal/notifications/model"
	"piped/internal/pagination"
	"piped/internal/secrets"
)

// Repository owns complete atomic persistence operations for this feature.
type Repository interface {
	NotificationsPage(context.Context, access.Actor, pagination.ListRequest) (pagination.Page[notificationmodel.NotificationTarget], error)
	VerifyVault(context.Context, *secrets.Vault) error
	NotificationTargets(context.Context, access.Actor) ([]notificationmodel.NotificationTarget, error)
	SaveNotificationTarget(context.Context, access.Actor, notificationmodel.NotificationTarget, bool, func(notificationmodel.NotificationTarget) error) (notificationmodel.NotificationTarget, error)
	DeleteNotificationTarget(context.Context, access.Actor, string, int64) error
	NotificationOutput(context.Context, string, string) (string, error)
}
