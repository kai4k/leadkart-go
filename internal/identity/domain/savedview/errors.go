package savedview

import "errors"

// ErrNotFound is answered when no live view the caller may act on.
var ErrNotFound = errors.New("savedview: not found")

// Refusals. The HTTP edge maps each to its own code.
var (
	// ErrUnknownList: the list key is not a registered list.
	ErrUnknownList = errors.New("savedview: unknown list")
	// ErrInvalidName: the name is empty, too long or holds characters a name may not.
	ErrInvalidName = errors.New("savedview: invalid name")
	// ErrInvalidVisibility: neither private nor team.
	ErrInvalidVisibility = errors.New("savedview: invalid visibility")
	// ErrInvalidPayload: the payload is not the declared shape.
	ErrInvalidPayload = errors.New("savedview: invalid payload")
	// ErrPayloadTooLarge: the payload is over [MaxPayloadBytes].
	ErrPayloadTooLarge = errors.New("savedview: payload too large")
	// ErrNotAlertable: the list raises no alerts.
	ErrNotAlertable = errors.New("savedview: list raises no alerts")
	// ErrTooManyViews: the owner already has [MaxLivePerList] live views of the list.
	ErrTooManyViews = errors.New("savedview: too many views")
	// ErrNameTaken: the owner already has a live view of the list by that name, whatever the case.
	ErrNameTaken = errors.New("savedview: name taken")
	// ErrAlreadyExists: the owner already has a default row for the list.
	ErrAlreadyExists = errors.New("savedview: default already exists")
)
