// Package preference is a signed-in person's look-and-feel settings (palette, mode, dock,
// density, transparency): one record per PERSON, not per company, so the look follows the
// person into every company they act in. The value lists mirror the web client's
// (features/preferences/schema.ts); the database repeats them in CHECK constraints.
package preference

import (
	"errors"
	"time"
)

// PersonID identifies the person the preferences belong to (the identity.persons id).
type PersonID string

// IsZero reports whether the id is empty.
func (id PersonID) IsZero() bool { return id == "" }

// String returns the id.
func (id PersonID) String() string { return string(id) }

// Palette is the colour palette.
type Palette string

// Mode is light, dark or follow the device.
type Mode string

// Dock is where the one dock sits.
type Dock string

// Density is the row/spacing density.
type Density string

// Transparency is how see-through bars and panels are.
type Transparency string

// The legal values of each axis. Keep in step with the web list and the CHECK constraints of
// migration 20261126000002: the database repeats these lists as defence in depth, so a NEW value
// (the palettes will grow with the brand) needs three changes in one pull request: this list, a
// migration that widens the CHECK, and the web (docs/BFF_API_CHANGES.md section 4g).
const (
	PaletteIris    Palette = "iris"
	PaletteOcean   Palette = "ocean"
	PaletteCoral   Palette = "coral"
	PaletteEmerald Palette = "emerald"

	ModeLight Mode = "light"
	ModeDark  Mode = "dark"
	ModeAuto  Mode = "auto"

	DockBottom Dock = "bottom"
	DockSide   Dock = "side"

	DensityComfortable Density = "comfortable"
	DensityCompact     Density = "compact"

	TransparencyGlass   Transparency = "glass"
	TransparencyReduced Transparency = "reduced"
	TransparencyOff     Transparency = "off"
)

// Field names and refusal codes of a [ValidationError] (the wire names).
const (
	FieldPalette      = "palette"
	FieldMode         = "mode"
	FieldDock         = "dock"
	FieldAutoHideDock = "auto_hide_dock"
	FieldDensity      = "density"
	FieldTransparency = "transparency"
	FieldShortcuts    = "shortcuts"

	CodeRequired  = "required"
	CodeNotInList = "not_in_list"
)

// ErrInvalid is matched (errors.Is) by every [ValidationError].
var ErrInvalid = errors.New("preference: invalid")

// ValidationError names every refused field with its stable codes.
type ValidationError struct{ Fields map[string][]string }

// Error implements error.
func (e *ValidationError) Error() string { return "preference: one or more fields are invalid" }

// Is makes errors.Is(err, ErrInvalid) match.
func (e *ValidationError) Is(target error) bool { return target == ErrInvalid }

// Values is the validated look: every field is a member of its list.
type Values struct {
	Palette      Palette
	Mode         Mode
	Dock         Dock
	AutoHideDock bool
	Density      Density
	Transparency Transparency
	// Shortcuts is whether single-key shortcuts are on (default on).
	Shortcuts bool
}

// Raw is the untrusted input of [NewValues]. AutoHideDock is a pointer so that an absent value
// is told apart from false.
type Raw struct {
	Palette      string
	Mode         string
	Dock         string
	AutoHideDock *bool
	Density      string
	Transparency string
	// Shortcuts is a pointer so that an absent value is told apart from false.
	Shortcuts *bool
}

// Defaults is what a person who never saved anything gets (the web defaults).
func Defaults() Values {
	return Values{
		Palette:      PaletteIris,
		Mode:         ModeLight,
		Dock:         DockBottom,
		AutoHideDock: false,
		Density:      DensityComfortable,
		Transparency: TransparencyGlass,
		Shortcuts:    true,
	}
}

// NewValues validates raw. Every refused field is named in the returned [*ValidationError]:
// "required" when empty or absent, "not_in_list" when not a listed value.
func NewValues(raw Raw) (Values, error) {
	fields := map[string][]string{}
	check := func(field, value string, allowed ...string) {
		switch {
		case value == "":
			fields[field] = []string{CodeRequired}
		case !contains(allowed, value):
			fields[field] = []string{CodeNotInList}
		}
	}
	check(FieldPalette, raw.Palette, string(PaletteIris), string(PaletteOcean), string(PaletteCoral), string(PaletteEmerald))
	check(FieldMode, raw.Mode, string(ModeLight), string(ModeDark), string(ModeAuto))
	check(FieldDock, raw.Dock, string(DockBottom), string(DockSide))
	check(FieldDensity, raw.Density, string(DensityComfortable), string(DensityCompact))
	check(FieldTransparency, raw.Transparency, string(TransparencyGlass), string(TransparencyReduced), string(TransparencyOff))
	if raw.Shortcuts == nil {
		fields[FieldShortcuts] = []string{CodeRequired}
	}
	if raw.AutoHideDock == nil {
		fields[FieldAutoHideDock] = []string{CodeRequired}
	}
	if len(fields) > 0 {
		return Values{}, &ValidationError{Fields: fields}
	}
	return Values{
		Palette:      Palette(raw.Palette),
		Mode:         Mode(raw.Mode),
		Dock:         Dock(raw.Dock),
		AutoHideDock: *raw.AutoHideDock,
		Density:      Density(raw.Density),
		Transparency: Transparency(raw.Transparency),
		Shortcuts:    *raw.Shortcuts,
	}, nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// Preferences is one person's saved look.
type Preferences struct {
	personID  PersonID
	values    Values
	updatedAt time.Time
}

// New creates a person's first saved look from already validated values.
func New(personID PersonID, values Values, now time.Time) (*Preferences, error) {
	if personID.IsZero() {
		return nil, errors.New("preference: person id required")
	}
	return &Preferences{personID: personID, values: values, updatedAt: now}, nil
}

// UnmarshalFromDB rehydrates a stored row; it validates nothing (the table's CHECKs did).
func UnmarshalFromDB(personID PersonID, values Values, updatedAt time.Time) *Preferences {
	return &Preferences{personID: personID, values: values, updatedAt: updatedAt}
}

// PersonID returns the owner.
func (p *Preferences) PersonID() PersonID { return p.personID }

// Values returns the saved look.
func (p *Preferences) Values() Values { return p.values }

// UpdatedAt returns when the look was last saved.
func (p *Preferences) UpdatedAt() time.Time { return p.updatedAt }

// Replace swaps the whole look for new, already validated values.
func (p *Preferences) Replace(values Values, now time.Time) {
	p.values = values
	p.updatedAt = now
}
