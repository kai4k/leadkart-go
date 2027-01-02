// Package ports holds the Notifications module's inbound HTTP + subscriber
// adapters. HTTP handlers translate request/response shapes into
// [app.Application] calls. Per ADR 0046 the wire shapes here are MIRRORED in
// api/openapi.yaml — adding a route or field requires a paired spec update
// (CI-gated by the route-spec-drift test).
package ports

import "time"

// NotificationDto is the wire shape of one inbox notification.
type NotificationDto struct {
	ID               string `json:"id"`
	Category         string `json:"category"`
	Title            string `json:"title"`
	Body             string `json:"body,omitzero"`
	State            string `json:"state"`
	SourceModule     string `json:"source_module,omitzero"`
	SourceEntityType string `json:"source_entity_type,omitzero"`
	SourceEntityID   string `json:"source_entity_id,omitzero"`
	DeepLink         string `json:"deep_link,omitzero"`
	// Target is the record or page the notification is about (INB-C2); absent when there is none.
	Target      *NotificationTargetDto `json:"target,omitzero"`
	CreatedAt   time.Time              `json:"created_at"`
	ReadAt      *time.Time             `json:"read_at,omitzero"`
	DismissedAt *time.Time             `json:"dismissed_at,omitzero"`
}

// NotificationTargetDto is a notification's link target: the web maps Kind to its own route. ID is the
// record's id where one may stand in a URL (a lead, an order, an invoice, a batch ...); a page-only kind
// (team, permission_requests, tasks, targets, leads) and anything naming a person or a member carry none.
type NotificationTargetDto struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitzero"`
}

// PreferenceDto is the caller's setting of one notification category. Mutable is false for the sign-in
// safety notices, which always arrive.
type PreferenceDto struct {
	Category string `json:"category"`
	Muted    bool   `json:"muted"`
	Mutable  bool   `json:"mutable"`
}

// PreferencesResponse is the wire shape for GET /api/v1/notifications/preferences.
type PreferencesResponse struct {
	Items []PreferenceDto `json:"items"`
}

// SetPreferenceRequest is the body of PUT /api/v1/notifications/preferences/{categoryId}.
type SetPreferenceRequest struct {
	Muted *bool `json:"muted"`
}

// ListNotificationsResponse is the wire shape for GET /api/v1/notifications.
type ListNotificationsResponse struct {
	Items      []NotificationDto `json:"items"`
	HasMore    bool              `json:"has_more"`
	NextCursor string            `json:"next_cursor,omitzero"`
}

// UnreadCountResponse is the wire shape for GET /api/v1/notifications/unread-count.
type UnreadCountResponse struct {
	UnreadCount int64 `json:"unread_count"`
	// LatestID is the caller's newest notification; absent when they have none.
	LatestID string `json:"latest_id,omitzero"`
}

// MarkAllReadResponse is the wire shape for POST /api/v1/notifications/read-all.
type MarkAllReadResponse struct {
	MarkedRead int64 `json:"marked_read"`
}

const (
	errCodeUnauthenticated       = "unauthenticated"
	errCodeInvalidCursor         = "invalid_cursor"
	errCodeInvalidState          = "invalid_state"
	errCodeInvalidCategory       = "invalid_category"
	errCodeInvalidPreference     = "invalid_preference"
	errCodeInvalidInclude        = "invalid_include"
	errCodeInvalidNotificationID = "invalid_notification_id"
	errCodeNotificationNotFound  = "notification_not_found"
	errCodeInvalidTransition     = "invalid_transition"
	errCodeInternalError         = "internal_error"
)
