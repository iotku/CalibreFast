package main

import "encoding/json"

// The account file: what GET /account/export writes (account_export.go) and
// POST /api/me/account-import reads (account_import.go). An account is one
// or more parts; each part stands on its own (its own header and shelf
// definitions, a share of the books) and imports in any order, any number
// of times. Everything in a part read on import is hostile: lengths are
// capped and uuids checked there before anything is stored.

const (
	accountFileFormat  = "calibrefast-account"
	accountFileVersion = 1
)

// accountPart is one file of an export.
type accountPart struct {
	Format     string `json:"format"`  // accountFileFormat
	Version    int    `json:"version"` // accountFileVersion
	ExportID   string `json:"export_id"`
	Part       int    `json:"part"` // 1-based
	Of         int    `json:"of"`
	ExportedAt int64  `json:"exported_at"` // unix seconds
	// LibraryID: the source library's Calibre library_id (metadata.db), so
	// the preview can say "the same library".
	LibraryID string `json:"library_id,omitempty"`

	// Account-wide settings: in part 1 only.
	Account *accountSettings `json:"account,omitempty"`
	// Shelves: the user's own shelves, in every part (small), so a part
	// creates only the ones its books are on. Keyed by Key, local to the export.
	Shelves []accountShelf `json:"shelves,omitempty"`
	Books   []accountBook  `json:"books"`
}

// accountSettings: what isn't about one book.
type accountSettings struct {
	Prefs      json.RawMessage `json:"prefs,omitempty"`       // user_prefs.prefs (userPrefs)
	TimeZone   string          `json:"time_zone,omitempty"`   // user_time_zones.zone
	HomeLayout json.RawMessage `json:"home_layout,omitempty"` // home_layout.layout
	HiddenTags []string        `json:"hidden_tags,omitempty"`
	TagPins    []accountPin    `json:"tag_pins,omitempty"`
	SeriesPins []accountPin    `json:"series_pins,omitempty"`
	// AggregateFavorites: favorite authors, series, tags, … by name, as
	// browsed (an author with a comma in the comma form, never "|").
	AggregateFavorites []accountAggFavorite `json:"aggregate_favorites,omitempty"`
}

type accountPin struct {
	Name         string `json:"name"`
	Position     *int64 `json:"position,omitempty"`
	ShowFinished bool   `json:"show_finished,omitempty"` // series_pins only
}

type accountAggFavorite struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Origin    string `json:"origin,omitempty"`
	CreatedAt int64  `json:"created_at,omitempty"`
	Position  *int64 `json:"position,omitempty"`
}

type accountShelf struct {
	Key         int    `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Private     bool   `json:"private,omitempty"`
	Position    *int64 `json:"position,omitempty"`
	CreatedAt   int64  `json:"created_at,omitempty"`
	// Pinned: on the user's Home (shelf_pins), at PinPosition.
	Pinned      bool   `json:"pinned,omitempty"`
	PinPosition *int64 `json:"pin_position,omitempty"`
	// Query: a dynamic shelf's Calibre search (shelf_dynamic.go). An
	// older server ignores it, making an empty ordinary shelf.
	Query string `json:"query,omitempty"`
}

// accountBook: one book (by its uuid on the source server) and the user's
// data about it. A book too big for one part appears in several, each with
// a share of its rows; import adds rows, so the shares add up.
type accountBook struct {
	UUID     string              `json:"uuid"`
	Identity userPlaceholderMeta `json:"identity"`
	// Kind: what the uuid was on the source: "book" (in its library, or
	// once), "placeholder" (a global one), "user_placeholder", or "unknown"
	// (nothing is known of it any more: only its reading stats come over).
	Kind string `json:"kind"`

	Favorite      *accountFavorite    `json:"favorite,omitempty"`
	Status        *accountStatus      `json:"status,omitempty"`
	Rating        *accountRating      `json:"rating,omitempty"`
	Progress      []accountProgress   `json:"progress,omitempty"`
	Bookmarks     []accountBookmark   `json:"bookmarks,omitempty"`
	Annotations   []accountAnnotation `json:"annotations,omitempty"`
	Activity      []accountActivity   `json:"activity,omitempty"`
	Events        []accountEvent      `json:"events,omitempty"`
	Shelves       []accountShelfEntry `json:"shelves,omitempty"`
	NotInterested int64               `json:"not_interested,omitempty"` // created_at; 0 = no
	OnDeckDismiss int64               `json:"on_deck_dismissed,omitempty"`
	MarkChanges   []accountMarkChange `json:"mark_changes,omitempty"`
}

type accountFavorite struct {
	CreatedAt int64  `json:"created_at"`
	Position  *int64 `json:"position,omitempty"`
}

type accountStatus struct {
	Status    string `json:"status"` // readingStatuses
	Source    string `json:"source"` // manual | auto
	UpdatedAt int64  `json:"updated_at"`
	Position  *int64 `json:"position,omitempty"`
}

// accountRating: the user's own rating of the book (user_rating.go).
type accountRating struct {
	Rating    int   `json:"rating"`     // 1–10, half stars
	UpdatedAt int64 `json:"updated_at"` // unix s
}

type accountProgress struct {
	Format    string  `json:"format"`
	Position  string  `json:"position"`
	Percent   float64 `json:"percent"`
	UpdatedAt int64   `json:"updated_at"` // ms
}

type accountBookmark struct {
	ClientID  string `json:"client_id"`
	Format    string `json:"format"`
	Position  string `json:"position"`
	Label     string `json:"label,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

type accountAnnotation struct {
	ClientID  string `json:"client_id"`
	Format    string `json:"format"`
	Anchor    string `json:"anchor"`
	Text      string `json:"text,omitempty"`
	Note      string `json:"note,omitempty"`
	Color     string `json:"color,omitempty"`
	Chapter   string `json:"chapter,omitempty"`
	Page      int64  `json:"page,omitempty"`
	CreatedAt int64  `json:"created_at"` // ms
	UpdatedAt int64  `json:"updated_at"` // ms
}

type accountActivity struct {
	Day       string `json:"day"` // YYYY-MM-DD
	ClientID  string `json:"client_id"`
	Pages     int64  `json:"pages"`
	Seconds   int64  `json:"seconds"`
	UpdatedAt int64  `json:"updated_at"`
}

type accountEvent struct {
	Kind string `json:"kind"` // started | finished
	At   int64  `json:"at"`
}

type accountShelfEntry struct {
	Shelf    int    `json:"shelf"` // accountShelf.Key
	AddedAt  int64  `json:"added_at"`
	Position *int64 `json:"position,omitempty"`
}

type accountMarkChange struct {
	Field     string `json:"field"`
	ChangedAt int64  `json:"changed_at"`
}

// userPlaceholderMeta: what's known of a book that may not be in this
// library: an imported book's identity, and a user placeholder's meta
// (user_placeholders.meta). Authors in the comma form.
type userPlaceholderMeta struct {
	Title       string   `json:"title"`
	Authors     []string `json:"authors,omitempty"`
	ISBNs       []string `json:"isbns,omitempty"`
	Series      string   `json:"series,omitempty"`
	SeriesIndex float64  `json:"series_index,omitempty"`
	Languages   []string `json:"languages,omitempty"`
	Publisher   string   `json:"publisher,omitempty"`
	PubDate     string   `json:"pubdate,omitempty"`
	// Hardcover: its book and edition ids, when known.
	HardcoverID      string `json:"hardcover_id,omitempty"`
	HardcoverEdition string `json:"hardcover_edition,omitempty"`
	// Digests: KOReader partial MD5s of the source's files (book_digests):
	// the same file here is the same book, positions and all.
	Digests []string `json:"digests,omitempty"`
	// Refused: uuids of books here (library books or global placeholders)
	// the user said this isn't (an import preview's match they turned
	// down): auto-fill never fills it with them (resolveUserPlaceholdersFor);
	// they can still fill it with one by hand. Local to this server: never
	// exported, and not taken from a file (refuseUserPlaceholderTarget).
	Refused []string `json:"refused,omitempty"`
}
