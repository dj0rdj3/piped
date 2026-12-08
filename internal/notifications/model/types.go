// Package model defines notifications values independent of persistence.
package model

type NotificationEndpoint struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

type NotificationSecret struct {
	Name       string `json:"-"`
	Ciphertext []byte `json:"-"`
}

type NotificationTarget struct {
	Endpoint       *NotificationEndpoint `json:"endpoint"`
	SecretNames    []string              `json:"secret_names"`
	Secrets        []NotificationSecret  `json:"-"`
	Type           string                `json:"type"`
	ID             string                `json:"id"`
	Name           string                `json:"name"`
	Method         string                `json:"method"`
	Body           string                `json:"body"`
	ContentType    string                `json:"content_type"`
	Enabled        bool                  `json:"enabled"`
	DefaultEnabled bool                  `json:"default_enabled"`
	Version        int64                 `json:"version"`
}

const MaxJobNotificationTargets = 64
