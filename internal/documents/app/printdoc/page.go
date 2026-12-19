package printdoc

// Orientation is how a page lies on A4.
type Orientation int

// The orientations.
const (
	OrientationPortrait Orientation = iota
	OrientationLandscape
)

// Page is one HTML page with its running header and footer and the files they refer to.
type Page struct {
	Index       []byte
	Header      []byte
	Footer      []byte
	Images      map[string][]byte
	Styles      map[string][]byte
	Orientation Orientation
}

// Picturer is a document's data: it embeds Sheet, whose Meta and Letterhead the running header
// reads and whose pictures travel with the page.
type Picturer interface {
	Pictures() map[string][]byte
}
