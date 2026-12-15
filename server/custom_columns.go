package main

// Calibre's custom columns (#genre, #read, #mysubseries, …): read into the
// catalog, shown on a book's page, edited, searched, filtered and sorted
// by, kept exactly as Calibre keeps them.
//
// How Calibre stores them (the source of truth):
//   - custom_columns lists them: id, label, name, datatype, is_multiple,
//     editable, display (JSON), normalized, mark_for_delete.
//   - Normalized columns (text, enumeration, series, rating) keep each
//     distinct value once, in custom_column_N(id, value), linked to books
//     by books_custom_column_N_link(book, value[, extra]); a series
//     column's extra is the book's number in it.
//   - The others (bool, int, float, datetime, comments) are
//     custom_column_N(book, value).
//   - metadata.opf has each as a calibre:user_metadata:#label <meta>
//     (pkg/opf/custom.go).
//
// Table names: only ever "custom_column_" + the column's integer id, as
// read from custom_columns. A label, a name or a value never goes into
// SQL other than as a ? argument.

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/iotku/CalibreFast/pkg/opf"
	"github.com/iotku/CalibreFast/pkg/textkey"
)

// customColumn is one of the library's custom columns.
type customColumn struct {
	ID         int32
	Label      string // without "#": "genre"
	Name       string // as shown: "Genre"
	Datatype   string // text, enumeration, series, rating, bool, int, float, datetime, comments, composite
	Multiple   bool   // text: several values
	Editable   bool
	Normalized bool
	Display    string // the display JSON, as stored (for metadata.opf)
	// From display:
	IsNames     bool     // a multiple text column of names: "A & B"
	EnumValues  []string // enumeration: the values allowed
	Description string
	HalfStars   bool   // rating: allow_half_stars
	InterpretAs string // comments: html (default), markdown, long-text, short-text
}

// supported: a column CalibreFast reads and writes. A composite column is
// computed by Calibre's template language: listed, never shown or edited.
func (c customColumn) supported() bool {
	switch c.Datatype {
	case "text", "enumeration", "series", "rating", "bool", "int", "float", "datetime", "comments":
		return true
	}
	return false
}

// editable: supported, and Calibre lets it be edited.
func (c customColumn) editable() bool { return c.supported() && c.Editable }

// inCatalog: kept in memory for every book. Comments can be long, and
// are only shown on the book's own page.
func (c customColumn) inCatalog() bool { return c.supported() && c.Datatype != "comments" }

// linked: its values are in custom_column_N, linked to books.
func (c customColumn) linked() bool {
	switch c.Datatype {
	case "text", "enumeration", "series", "rating":
		return true
	}
	return false
}

// table and linkTable are its tables' names: from the integer id only.
func (c customColumn) table() string     { return fmt.Sprintf("custom_column_%d", c.ID) }
func (c customColumn) linkTable() string { return fmt.Sprintf("books_custom_column_%d_link", c.ID) }

// separator joins a multiple column's values for show and for typing.
func (c customColumn) separator() string {
	if c.IsNames {
		return " & "
	}
	return ", "
}

// customColumnByLabel finds a column by label, "#" or not, any case.
func customColumnByLabel(cols []customColumn, label string) (customColumn, bool) {
	label = strings.TrimPrefix(label, "#")
	for _, c := range cols {
		if strings.EqualFold(c.Label, label) {
			return c, true
		}
	}
	return customColumn{}, false
}

// loadCustomColumns lists the library's custom columns, by id; none in a
// library without the table (not a Calibre library, or a test's).
func loadCustomColumns(db queryer) ([]customColumn, error) {
	have, err := db.Query(`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'custom_columns'`)
	if err != nil {
		return nil, err
	}
	found := have.Next()
	have.Close()
	if !found {
		return nil, have.Err()
	}
	rows, err := db.Query(`SELECT id, label, name, datatype, is_multiple, editable, COALESCE(display, '{}'), normalized
		FROM custom_columns WHERE NOT mark_for_delete ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []customColumn
	for rows.Next() {
		var c customColumn
		if err := rows.Scan(&c.ID, &c.Label, &c.Name, &c.Datatype, &c.Multiple, &c.Editable, &c.Display, &c.Normalized); err != nil {
			return nil, err
		}
		var d struct {
			IsNames        bool     `json:"is_names"`
			EnumValues     []string `json:"enum_values"`
			Description    string   `json:"description"`
			AllowHalfStars bool     `json:"allow_half_stars"`
			InterpretAs    string   `json:"interpret_as"`
		}
		_ = json.Unmarshal([]byte(c.Display), &d) // a display we can't read: Calibre's defaults
		c.IsNames, c.EnumValues, c.Description, c.HalfStars, c.InterpretAs = d.IsNames, d.EnumValues, d.Description, d.AllowHalfStars, d.InterpretAs
		if c.InterpretAs == "" {
			c.InterpretAs = "html"
		}
		// Only the kinds of table Calibre makes for the datatype: a column
		// that says otherwise isn't one we understand.
		if c.supported() && c.linked() != c.Normalized {
			c.Datatype = "unsupported:" + c.Datatype
		}
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

// ---------------------------------------------------------------------------
// In the catalog
// ---------------------------------------------------------------------------

// customCell is a book's value in one custom column, as the catalog keeps
// it. A book has a cell only for the columns it has a value in.
type customCell struct {
	Col   int32    // customColumn.ID
	Names []string `json:",omitempty"` // text, enumeration, series: the value(s), in order
	Num   float64  `json:",omitempty"` // int, float, rating (0–10), bool (0, 1), series: the book's number
	Date  string   `json:",omitempty"` // datetime, as stored
}

// custom returns the book's cell in column col.
func (b *catalogBook) custom(col int32) (customCell, bool) {
	for _, c := range b.Custom {
		if c.Col == col {
			return c, true
		}
	}
	return customCell{}, false
}

// loadCatalogCustom reads the custom columns' values of books (at: by
// books.id), where/args choosing the books as loadCatalogBooks does
// (alias l).
func loadCatalogCustom(db queryer, cols []customColumn, where string, args []any, at map[int64]int, books []catalogBook) error {
	for _, c := range cols {
		if !c.inCatalog() {
			continue
		}
		var q string
		switch {
		case c.Datatype == "series":
			q = `SELECT l.book, v.value, COALESCE(l.extra, 1) FROM ` + c.linkTable() + ` l JOIN ` + c.table() + ` v ON v.id = l.value` + where + ` ORDER BY l.id`
		case c.linked():
			q = `SELECT l.book, v.value, 0 FROM ` + c.linkTable() + ` l JOIN ` + c.table() + ` v ON v.id = l.value` + where + ` ORDER BY l.id`
		default:
			q = `SELECT l.book, l.value, 0 FROM ` + c.table() + ` l` + where
		}
		rows, err := db.Query(q, args...)
		if err != nil {
			return fmt.Errorf("custom column #%s: %w", c.Label, err)
		}
		for rows.Next() {
			var book int64
			var val sql.NullString
			var extra float64
			if err := rows.Scan(&book, &val, &extra); err != nil {
				rows.Close()
				return err
			}
			i, ok := at[book]
			if !ok || !val.Valid {
				continue
			}
			b := &books[i]
			cell := -1
			for k := range b.Custom {
				if b.Custom[k].Col == c.ID {
					cell = k
				}
			}
			if cell < 0 {
				b.Custom = append(b.Custom, customCell{Col: c.ID})
				cell = len(b.Custom) - 1
			}
			setCatalogCell(&b.Custom[cell], c, val.String, extra)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	for i := range books {
		books[i].Custom = slices.Clip(books[i].Custom)
	}
	return nil
}

func setCatalogCell(cell *customCell, c customColumn, val string, extra float64) {
	switch c.Datatype {
	case "text", "enumeration":
		cell.Names = append(cell.Names, val)
	case "series":
		cell.Names, cell.Num = []string{val}, extra
	case "rating":
		f, _ := strconv.ParseFloat(val, 64)
		cell.Num = min(max(f, 0), 10)
	case "bool":
		if b, ok := parseCustomBool(val); ok && b {
			cell.Num = 1
		}
	case "int", "float":
		cell.Num, _ = strconv.ParseFloat(val, 64)
	case "datetime":
		cell.Date = val
	}
}

// customCellValue is a catalog cell as the editor's value.
func customCellValue(c customColumn, cell customCell) opf.CustomValue {
	switch c.Datatype {
	case "text", "enumeration":
		return opf.CustomValue{Values: slices.Clone(cell.Names)}
	case "series":
		return opf.CustomValue{Values: slices.Clone(cell.Names), Index: strconv.FormatFloat(cell.Num, 'f', -1, 64)}
	case "bool":
		return opf.CustomValue{Value: strconv.FormatBool(cell.Num != 0)}
	case "rating", "int", "float":
		return opf.CustomValue{Value: strconv.FormatFloat(cell.Num, 'f', -1, 64)}
	case "datetime":
		return opf.CustomValue{Value: normalizeDateOnly(cell.Date)}
	}
	return opf.CustomValue{}
}

// customCellText is the cell as shown: "Fantasy, Horror", "Yes", "3 (2.5)".
func customCellText(c customColumn, cell customCell) string {
	switch c.Datatype {
	case "text", "enumeration":
		return strings.Join(cell.Names, c.separator())
	case "series":
		if len(cell.Names) == 0 {
			return ""
		}
		return cell.Names[0] + " [" + strconv.FormatFloat(cell.Num, 'f', -1, 64) + "]"
	case "bool":
		if cell.Num != 0 {
			return "Yes"
		}
		return "No"
	case "rating":
		return ratingText(int(cell.Num))
	case "int":
		return strconv.FormatInt(int64(cell.Num), 10)
	case "float":
		return strconv.FormatFloat(cell.Num, 'f', -1, 64)
	case "datetime":
		return normalizeDateOnly(cell.Date)
	}
	return ""
}

// ratingText: "4½ stars", from 0–10 half-stars.
func ratingText(r int) string {
	stars := strconv.Itoa(r / 2)
	if r%2 == 1 {
		stars += "½"
	}
	if r == 2 {
		return stars + " star"
	}
	return stars + " stars"
}

func parseCustomBool(s string) (value, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "y", "checked":
		return true, true
	case "0", "false", "no", "n", "unchecked":
		return false, true
	}
	return false, false
}

// ---------------------------------------------------------------------------
// One book, from metadata.db
// ---------------------------------------------------------------------------

// readBookCustom is the book's value in every supported column, comments
// too, an empty value where it has none: what the editor starts from and
// the edit log keeps, so an undo also clears what an edit set.
func readBookCustom(db queryer, bookID int64, cols []customColumn) (map[string]opf.CustomValue, error) {
	if len(cols) == 0 {
		return nil, nil
	}
	books := []catalogBook{{ID: bookID}}
	at := map[int64]int{bookID: 0}
	if err := loadCatalogCustom(db, cols, ` WHERE l.book = ?`, []any{bookID}, at, books); err != nil {
		return nil, err
	}
	out := map[string]opf.CustomValue{}
	for _, c := range cols {
		if !c.supported() {
			continue
		}
		if c.Datatype == "comments" {
			text, err := readCustomComments(db, bookID, c)
			if err != nil {
				return nil, err
			}
			out[c.Label] = opf.CustomValue{Value: text}
			continue
		}
		var v opf.CustomValue
		if cell, ok := books[0].custom(c.ID); ok {
			v = customCellValue(c, cell)
		}
		out[c.Label] = v
	}
	return out, nil
}

func readCustomComments(db queryer, bookID int64, c customColumn) (string, error) {
	rows, err := db.Query(`SELECT value FROM `+c.table()+` WHERE book = ?`, bookID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var text sql.NullString
	if rows.Next() {
		if err := rows.Scan(&text); err != nil {
			return "", err
		}
	}
	return text.String, rows.Err()
}

// ---------------------------------------------------------------------------
// Writing
// ---------------------------------------------------------------------------

var errCustomColumn = errors.New("custom column")

// cleanCustomValue checks v for column c and puts it as it's stored: the
// values trimmed and de-duplicated, numbers as numbers, a date as a date.
func cleanCustomValue(c customColumn, v opf.CustomValue) (opf.CustomValue, error) {
	bad := func(format string, a ...any) (opf.CustomValue, error) {
		return opf.CustomValue{}, fmt.Errorf("%w #%s: %s", errCustomColumn, c.Label, fmt.Sprintf(format, a...))
	}
	if v.Empty() {
		return opf.CustomValue{}, nil
	}
	val := strings.TrimSpace(v.Value)
	switch c.Datatype {
	case "text", "enumeration", "series":
		var names []string
		seen := map[string]bool{}
		for _, s := range v.Values {
			s = strings.Join(strings.Fields(s), " ")
			if k := strings.ToLower(s); s != "" && !seen[k] {
				seen[k] = true
				names = append(names, s)
			}
		}
		if len(names) == 0 {
			return opf.CustomValue{}, nil
		}
		if !(c.Datatype == "text" && c.Multiple) {
			names = names[:1]
		}
		if c.Datatype == "enumeration" {
			i := slices.IndexFunc(c.EnumValues, func(e string) bool { return strings.EqualFold(e, names[0]) })
			if i < 0 {
				return bad("%q isn't one of its values", names[0])
			}
			names[0] = c.EnumValues[i]
		}
		if c.Datatype != "series" {
			return opf.CustomValue{Values: names}, nil
		}
		index := 1.0
		if s := strings.TrimSpace(v.Index); s != "" {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
				return bad("the number in the series must be a number")
			}
			index = f
		}
		return opf.CustomValue{Values: names, Index: strconv.FormatFloat(index, 'f', -1, 64)}, nil
	case "rating":
		f, err := strconv.ParseFloat(val, 64)
		if err != nil || f < 0 || f > 10 {
			return bad("a rating is 0 to 10 half-stars")
		}
		r := int(math.Round(f))
		if !c.HalfStars && r%2 == 1 {
			r++ // whole stars only, as Calibre's editor would
		}
		if r == 0 {
			return opf.CustomValue{}, nil
		}
		return opf.CustomValue{Value: strconv.Itoa(r)}, nil
	case "bool":
		b, ok := parseCustomBool(val)
		if !ok {
			return bad("yes or no")
		}
		return opf.CustomValue{Value: strconv.FormatBool(b)}, nil
	case "int":
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return bad("a whole number")
		}
		return opf.CustomValue{Value: strconv.FormatInt(n, 10)}, nil
	case "float":
		f, err := strconv.ParseFloat(val, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return bad("a number")
		}
		return opf.CustomValue{Value: strconv.FormatFloat(f, 'f', -1, 64)}, nil
	case "datetime":
		t, err := opf.ParseAnyDate(val)
		if err != nil {
			return bad("a date")
		}
		return opf.CustomValue{Value: t.Format("2006-01-02")}, nil
	case "comments":
		return opf.CustomValue{Value: val}, nil
	}
	return bad("can't be edited here")
}

// customDBDate is a date as Calibre stores one it was given without a
// time: noon UTC, so it's the same day wherever it's shown.
func customDBDate(day string) string { return day + " 12:00:00+00:00" }

// setBookCustom writes v (cleaned) as the book's value in column c, in
// tx: Calibre's tables only, metadata.opf is written after (syncCustomOPF).
// Values of a linked column no book uses any more are deleted, as Calibre
// does.
func setBookCustom(tx *sql.Tx, bookID int64, c customColumn, v opf.CustomValue) error {
	if !c.linked() {
		if _, err := tx.Exec(`DELETE FROM `+c.table()+` WHERE book = ?`, bookID); err != nil {
			return err
		}
		if v.Empty() {
			return nil
		}
		var value any = v.Value
		switch c.Datatype {
		case "bool":
			b, _ := parseCustomBool(v.Value)
			value = b
		case "int":
			value, _ = strconv.ParseInt(v.Value, 10, 64)
		case "float":
			value, _ = strconv.ParseFloat(v.Value, 64)
		case "datetime":
			value = customDBDate(v.Value)
		}
		_, err := tx.Exec(`INSERT INTO `+c.table()+` (book, value) VALUES (?, ?)`, bookID, value)
		return err
	}

	var old []int64
	rows, err := tx.Query(`SELECT value FROM `+c.linkTable()+` WHERE book = ?`, bookID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		old = append(old, id)
	}
	rows.Close()
	if _, err := tx.Exec(`DELETE FROM `+c.linkTable()+` WHERE book = ?`, bookID); err != nil {
		return err
	}

	var values []any
	switch c.Datatype {
	case "rating":
		if !v.Empty() {
			r, _ := strconv.Atoi(v.Value)
			values = []any{r}
		}
	default:
		for _, s := range v.Values {
			values = append(values, s)
		}
	}
	for _, value := range values {
		var id int64
		err := tx.QueryRow(`SELECT id FROM `+c.table()+` WHERE value = ?`, value).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			res, iErr := tx.Exec(`INSERT INTO `+c.table()+` (value) VALUES (?)`, value)
			if iErr != nil {
				return iErr
			}
			id, err = res.LastInsertId()
		}
		if err != nil {
			return err
		}
		if c.Datatype == "series" {
			index, _ := strconv.ParseFloat(v.Index, 64)
			_, err = tx.Exec(`INSERT INTO `+c.linkTable()+` (book, value, extra) VALUES (?, ?, ?)`, bookID, id, index)
		} else {
			_, err = tx.Exec(`INSERT OR IGNORE INTO `+c.linkTable()+` (book, value) VALUES (?, ?)`, bookID, id)
		}
		if err != nil {
			return err
		}
	}
	for _, id := range old {
		if _, err := tx.Exec(`DELETE FROM `+c.table()+` WHERE id = ? AND NOT EXISTS (SELECT 1 FROM `+c.linkTable()+` WHERE value = ?)`, id, id); err != nil {
			return err
		}
	}
	return nil
}

// writeBookCustom writes the columns in want that differ from the book's
// values now, in tx; unknown and read-only columns are an error, and
// nothing is written. It answers the columns written, cleaned, for
// metadata.opf.
func writeBookCustom(tx *sql.Tx, bookID int64, want map[string]opf.CustomValue) (map[string]opf.CustomValue, []customColumn, error) {
	if len(want) == 0 {
		return nil, nil, nil
	}
	cols, err := loadCustomColumns(tx)
	if err != nil {
		return nil, nil, err
	}
	now, err := readBookCustom(tx, bookID, cols)
	if err != nil {
		return nil, nil, err
	}
	// Checked first, all of them: an error writes nothing. A column sent
	// as it is (the editor and the edit log send every column) is no
	// change, read-only or not.
	type change struct {
		col customColumn
		v   opf.CustomValue
	}
	var changes []change
	for label, v := range want {
		c, ok := customColumnByLabel(cols, label)
		if !ok {
			return nil, nil, fmt.Errorf("%w #%s: the library has no such column", errCustomColumn, label)
		}
		if sameCustomValue(now[c.Label], v) {
			continue
		}
		if !c.editable() {
			return nil, nil, fmt.Errorf("%w #%s: can't be edited", errCustomColumn, c.Label)
		}
		clean, err := cleanCustomValue(c, v)
		if err != nil {
			return nil, nil, err
		}
		if !sameCustomValue(now[c.Label], clean) {
			changes = append(changes, change{c, clean})
		}
	}
	written := map[string]opf.CustomValue{}
	for _, ch := range changes {
		if err := setBookCustom(tx, bookID, ch.col, ch.v); err != nil {
			return nil, nil, fmt.Errorf("custom column #%s: %w", ch.col.Label, err)
		}
		written[ch.col.Label] = ch.v
	}
	return written, cols, nil
}

func sameCustomValue(a, b opf.CustomValue) bool {
	if a.Empty() || b.Empty() {
		return a.Empty() == b.Empty()
	}
	return slices.Equal(a.Values, b.Values) && a.Value == b.Value && a.Index == b.Index
}

// syncCustomOPF writes the columns in written into m's
// calibre:user_metadata metas, keeping each one's other keys; a column the
// OPF has no <meta> for gets one as Calibre writes it.
func syncCustomOPF(m *opf.Metadata, cols []customColumn, written map[string]opf.CustomValue) {
	for label, v := range written {
		c, ok := customColumnByLabel(cols, label)
		if !ok {
			continue
		}
		um := m.UserMetadata(c.Label)
		if um == nil {
			um = calibreUserMetadata(c)
		}
		um["#value#"], um["#extra#"] = customOPFValue(c, v)
		if err := m.SetUserMetadata(c.Label, um); err != nil {
			logErr(err, "metadata.opf: custom column #"+c.Label)
		}
	}
}

// customOPFValue is v as Calibre's #value# and #extra#.
func customOPFValue(c customColumn, v opf.CustomValue) (value, extra any) {
	if v.Empty() {
		if c.Datatype == "text" && c.Multiple {
			return []string{}, nil
		}
		return nil, nil
	}
	switch c.Datatype {
	case "text":
		if c.Multiple {
			return v.Values, nil
		}
		return v.Values[0], nil
	case "enumeration":
		return v.Values[0], nil
	case "series":
		index, _ := strconv.ParseFloat(v.Index, 64)
		return v.Values[0], index
	case "bool":
		b, _ := parseCustomBool(v.Value)
		return b, nil
	case "rating", "int":
		n, _ := strconv.ParseInt(v.Value, 10, 64)
		return n, nil
	case "float":
		f, _ := strconv.ParseFloat(v.Value, 64)
		return f, nil
	case "datetime":
		return v.Value + "T12:00:00+00:00", nil
	}
	return v.Value, nil
}

// calibreUserMetadata is the definition Calibre writes for column c in a
// metadata.opf, before the value.
func calibreUserMetadata(c customColumn) map[string]any {
	var display any = map[string]any{}
	_ = json.Unmarshal([]byte(c.Display), &display)
	multiple := map[string]any{}
	if c.Multiple {
		multiple = map[string]any{"cache_to_list": "|", "ui_to_list": ",", "list_to_ui": ", "}
		if c.IsNames {
			multiple = map[string]any{"cache_to_list": "|", "ui_to_list": "&", "list_to_ui": " & "}
		}
	}
	return map[string]any{
		"table":         c.table(),
		"column":        "value",
		"datatype":      c.Datatype,
		"is_multiple":   multiple,
		"is_multiple2":  multiple,
		"kind":          "field",
		"name":          c.Name,
		"search_terms":  []string{"#" + c.Label},
		"label":         c.Label,
		"colnum":        c.ID,
		"display":       display,
		"is_custom":     true,
		"is_category":   c.linked(),
		"link_column":   "value",
		"category_sort": "value",
		"is_csp":        false,
		"is_editable":   c.Editable,
	}
}

// ---------------------------------------------------------------------------
// On the book's page
// ---------------------------------------------------------------------------

// customField is one custom column's value on a book's page.
type customField struct {
	Name        string // the column's name
	Description string // its description, for a tooltip
	Text        string // the value as shown
	Links       []customLink
	HTML        template.HTML // a comments column of HTML, sanitized
}

// customLink is one value of a text, enumeration or series column, linked
// to the books that have it.
type customLink struct {
	Text, Href, Sep string
}

// customSearchHref is the search for the books whose #label is value,
// exactly.
func customSearchHref(label, value string) string {
	value = strings.ReplaceAll(value, `"`, "")
	return "/search?q=" + url.QueryEscape("#"+label+`:"=`+value+`"`)
}

// bookCustomFields is the book's custom column values, as its page shows
// them: the details list's and the notes (comments columns).
func bookCustomFields(uuid string) (fields, notes []customField) {
	c := currentCatalog()
	b, ok := c.lookup(uuid)
	if !ok || len(c.customCols) == 0 {
		return nil, nil
	}
	for _, col := range c.customCols {
		if !col.supported() {
			continue
		}
		f := customField{Name: col.Name, Description: col.Description}
		if col.Datatype == "comments" {
			text, err := readCustomComments(calibreDB, b.ID, col)
			if err != nil {
				logErr(err, "book page: custom column #"+col.Label)
				continue
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			if col.InterpretAs == "html" {
				f.HTML = template.HTML(sanitizeDescription(text)) // bluemonday's descriptionPolicy
				if strings.TrimSpace(string(f.HTML)) == "" {
					continue
				}
			} else {
				f.Text = text
			}
			notes = append(notes, f)
			continue
		}
		cell, ok := b.custom(col.ID)
		if !ok {
			continue
		}
		f.Text = customCellText(col, cell)
		switch col.Datatype {
		case "text", "enumeration", "series":
			for i, name := range cell.Names {
				l := customLink{Text: name, Href: customSearchHref(col.Label, name), Sep: col.separator()}
				if col.Datatype == "series" && i == 0 {
					l.Text = f.Text
				}
				f.Links = append(f.Links, l)
			}
		}
		fields = append(fields, f)
	}
	return fields, notes
}

// ---------------------------------------------------------------------------
// In the editor
// ---------------------------------------------------------------------------

// customEditField is one custom column in the metadata editor
// (templates/book-edit.html, web/custom-fields.ts).
type customEditField struct {
	Label, Name, Description, Datatype string
	Multiple, IsNames, Editable        bool
	HalfStars                          bool
	HTML                               bool // a comments column of HTML: the description's editor
	EnumValues                         []string
	Value                              opf.CustomValue
	Text                               string // text columns: the values as typed, joined
	Initial                            string // Value as JSON, to tell what changed
}

// RatingChoices are a rating column's choices: 0–10 half-stars, or whole
// stars only.
func (f customEditField) RatingChoices() []customLink {
	var out []customLink
	for r := 10; r >= 1; r-- {
		if f.HalfStars || r%2 == 0 {
			out = append(out, customLink{Href: strconv.Itoa(r), Text: ratingText(r)})
		}
	}
	return out
}

// bookCustomEditFields is the book's custom columns as its editor shows them.
func bookCustomEditFields(m *opf.Metadata) []customEditField {
	cols, err := loadCustomColumns(calibreDB)
	if err != nil {
		logErr(err, "editor: custom columns")
		return nil
	}
	var out []customEditField
	for _, c := range cols {
		if !c.supported() {
			continue
		}
		v := m.Custom[c.Label]
		f := customEditField{
			Label: c.Label, Name: c.Name, Description: c.Description, Datatype: c.Datatype,
			Multiple: c.Multiple, IsNames: c.IsNames, Editable: c.editable(), HalfStars: c.HalfStars,
			HTML: c.Datatype == "comments" && c.InterpretAs == "html", EnumValues: c.EnumValues,
			Value: v, Text: strings.Join(v.Values, c.separator()),
		}
		data, _ := json.Marshal(v)
		f.Initial = string(data)
		out = append(out, f)
	}
	return out
}

// ---------------------------------------------------------------------------
// In the bulk editor
// ---------------------------------------------------------------------------

// tableCustomColumn is a custom column as the bulk editor lists it (TS:
// CustomColumnDef in web/types.ts).
type tableCustomColumn struct {
	Label      string   `json:"label"`
	Name       string   `json:"name"`
	Datatype   string   `json:"datatype"`
	Multiple   bool     `json:"multiple,omitempty"`
	IsNames    bool     `json:"is_names,omitempty"`
	Editable   bool     `json:"editable,omitempty"`
	HalfStars  bool     `json:"half_stars,omitempty"`
	EnumValues []string `json:"enum_values,omitempty"`
}

// tableCustomColumns are the columns the bulk editor shows: not comments,
// which a table cell can't hold.
func tableCustomColumns() []tableCustomColumn {
	out := []tableCustomColumn{}
	for _, c := range currentCatalog().customCols {
		if !c.inCatalog() {
			continue
		}
		out = append(out, tableCustomColumn{
			Label: c.Label, Name: c.Name, Datatype: c.Datatype, Multiple: c.Multiple, IsNames: c.IsNames,
			Editable: c.editable(), HalfStars: c.HalfStars, EnumValues: c.EnumValues,
		})
	}
	return out
}

// catalogTableCustom is a catalog book's cells as its table row has them.
func catalogTableCustom(cols []customColumn, cells []customCell) map[string]opf.CustomValue {
	if len(cells) == 0 {
		return nil
	}
	out := make(map[string]opf.CustomValue, len(cells))
	for _, cell := range cells {
		i := slices.IndexFunc(cols, func(c customColumn) bool { return c.ID == cell.Col })
		if i < 0 {
			continue
		}
		if v := customCellValue(cols[i], cell); !v.Empty() {
			out[cols[i].Label] = v
		}
	}
	return out
}

// tableBooksCustom reads the rows' custom column values from metadata.db.
func tableBooksCustom(db *sql.DB, rows []tableBook) error {
	cols, err := loadCustomColumns(db)
	if err != nil || len(cols) == 0 || len(rows) == 0 {
		return err
	}
	books := make([]catalogBook, len(rows))
	at := make(map[int64]int, len(rows))
	ids := make([]any, len(rows))
	for i, r := range rows {
		books[i].ID, at[r.ID], ids[i] = r.ID, i, r.ID
	}
	where := ` WHERE l.book IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `)`
	if len(rows) > 900 { // SQLite's limit on arguments: every book's rows instead
		where, ids = "", nil
	}
	if err := loadCatalogCustom(db, cols, where, ids, at, books); err != nil {
		return err
	}
	for i := range rows {
		rows[i].Custom = catalogTableCustom(cols, books[i].Custom)
	}
	return nil
}

func nonEmptyCustom(m map[string]opf.CustomValue) map[string]opf.CustomValue {
	var out map[string]opf.CustomValue
	for label, v := range m {
		if v.Empty() {
			continue
		}
		if out == nil {
			out = map[string]opf.CustomValue{}
		}
		out[label] = v
	}
	return out
}

// customTableSortKey sorts the table by a custom column ("custom:genre"):
// numbers as numbers, dates and text as text.
func customTableSortKey(key string) (func(b *tableBook) string, bool) {
	label, ok := strings.CutPrefix(key, "custom:")
	if !ok {
		return nil, false
	}
	c, ok := customColumnByLabel(currentCatalog().customCols, label)
	if !ok || !c.inCatalog() {
		return nil, false
	}
	return func(b *tableBook) string {
		v, ok := b.Custom[c.Label]
		if !ok || v.Empty() {
			return ""
		}
		switch c.Datatype {
		case "int", "float", "rating":
			f, _ := strconv.ParseFloat(v.Value, 64)
			return fmt.Sprintf("%024.6f", f+1e12) // negative numbers first, all the same width
		case "bool":
			return v.Value
		case "series":
			index, _ := strconv.ParseFloat(v.Index, 64)
			return fmt.Sprintf("%s\x00%016.4f", strings.Join(v.Values, ""), index)
		}
		if v.Value != "" {
			return v.Value
		}
		return strings.Join(v.Values, ", ")
	}, true
}

// bulkCustomEdit is what a bulk edit does to one custom column: Set
// replaces the value ({} clears it); Add and Remove change a column of
// several values (text), Remove in any case.
type bulkCustomEdit struct {
	Set    *opf.CustomValue `json:"set,omitempty"`
	Add    []string         `json:"add,omitempty"`
	Remove []string         `json:"remove,omitempty"`
}

// cleanBulkCustom checks a bulk edit's custom columns against the
// library's, before anything is queued, and puts each Set value as it's
// stored.
func cleanBulkCustom(edits map[string]*bulkCustomEdit) error {
	if len(edits) == 0 {
		return nil
	}
	cols, err := loadCustomColumns(calibreDB)
	if err != nil {
		return err
	}
	for label, e := range edits {
		c, ok := customColumnByLabel(cols, label)
		if !ok {
			return fmt.Errorf("%w #%s: the library has no such column", errCustomColumn, label)
		}
		if !c.editable() || c.Datatype == "comments" {
			return fmt.Errorf("%w #%s: can't be edited here", errCustomColumn, c.Label)
		}
		if e == nil || (e.Set == nil && len(e.Add) == 0 && len(e.Remove) == 0) {
			return fmt.Errorf("%w #%s: nothing to change", errCustomColumn, c.Label)
		}
		if (len(e.Add) > 0 || len(e.Remove) > 0) && !(c.Datatype == "text" && c.Multiple) {
			return fmt.Errorf("%w #%s: has one value: set it", errCustomColumn, c.Label)
		}
		if e.Set != nil {
			v, err := cleanCustomValue(c, *e.Set)
			if err != nil {
				return err
			}
			e.Set = &v
		}
		if label != c.Label {
			delete(edits, label)
			edits[c.Label] = e
		}
	}
	return nil
}

// applyBulkCustom makes the edits to m's custom columns.
func applyBulkCustom(edits map[string]*bulkCustomEdit, m *opf.Metadata) {
	if len(edits) == 0 {
		return
	}
	if m.Custom == nil {
		m.Custom = map[string]opf.CustomValue{}
	} else {
		m.Custom = maps.Clone(m.Custom)
	}
	for label, e := range edits {
		if e == nil {
			continue
		}
		v := m.Custom[label]
		if e.Set != nil {
			v = *e.Set
		}
		if len(e.Remove) > 0 {
			gone := map[string]bool{}
			for _, s := range e.Remove {
				gone[strings.ToLower(strings.TrimSpace(s))] = true
			}
			v.Values = slices.DeleteFunc(slices.Clone(v.Values), func(s string) bool { return gone[strings.ToLower(s)] })
		}
		for _, s := range e.Add {
			s = strings.Join(strings.Fields(s), " ")
			if s != "" && !slices.ContainsFunc(v.Values, func(x string) bool { return strings.EqualFold(x, s) }) {
				v.Values = append(slices.Clone(v.Values), s)
			}
		}
		m.Custom[label] = v
	}
}

// ---------------------------------------------------------------------------
// Searching
// ---------------------------------------------------------------------------

// customTermScore is how well a #label: search term matches a book's cell
// (has: it has one), 0 if it doesn't (search.go):
//   - true / false (or empty): any value / none
//   - bool: yes, no (true and false too, as Calibre)
//   - int, float: 300, =300, >300, >=300, <300, <=300; a rating in stars
//     as rating: is, 4 being 4 or more
//   - datetime: 2024, 2024-03, 2024-03-05, with the same operators
//   - text, enumeration, series: its words, as a tag's; "=Name" exactly
func customTermScore(c customColumn, cell customCell, has bool, raw, phrase string) int {
	q := strings.ToLower(strings.TrimSpace(raw))
	if c.Datatype == "bool" {
		switch q {
		case "yes", "true", "checked", "1":
			return b2i(has && cell.Num != 0)
		case "no", "false", "unchecked", "0":
			return b2i(has && cell.Num == 0)
		case "empty", "_empty":
			return b2i(!has)
		}
		return 0
	}
	switch q {
	case "true":
		return b2i(has)
	case "false", "empty", "_empty":
		return b2i(!has)
	}
	if !has {
		return 0
	}
	op, val := searchOperator(q)
	switch c.Datatype {
	case "int", "float":
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return 0
		}
		return b2i(compareOp(op, cmpFloat(cell.Num, f)))
	case "rating":
		if op == "" {
			return b2i(ratingMatches(int(cell.Num), val))
		}
		stars, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return 0
		}
		return b2i(compareOp(op, cmpFloat(cell.Num, math.Round(stars*2))))
	case "datetime":
		day := normalizeDateOnly(cell.Date)
		if val == "" || len(day) < len(val) {
			return 0
		}
		day = day[:len(val)] // 2024 compares with the year, 2024-03 the month
		if op == "" {
			op = "="
		}
		return b2i(compareOp(op, strings.Compare(day, val)))
	}
	// text, enumeration, series
	if op == "=" {
		want := textkey.Fold(val)
		for _, name := range cell.Names {
			if textkey.Fold(name) == want {
				return fieldWeight[fieldTag] * matchWhole
			}
		}
		return 0
	}
	if phrase == "" {
		return 0
	}
	return fieldWeight[fieldTag] * matchHay(searchHay(cell.Names...), phrase)
}

// searchOperator splits ">=300" into ">=" and "300"; "" without one.
func searchOperator(q string) (op, val string) {
	for _, op := range []string{">=", "<=", "=", ">", "<"} {
		if v, ok := strings.CutPrefix(q, op); ok {
			return op, strings.TrimSpace(v)
		}
	}
	return "", q
}

func compareOp(op string, c int) bool {
	switch op {
	case ">":
		return c > 0
	case ">=":
		return c >= 0
	case "<":
		return c < 0
	case "<=":
		return c <= 0
	}
	return c == 0
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// The filter rail
// ---------------------------------------------------------------------------

// customFacet is a custom column the filter rail filters by (browse.go):
// text, enumeration and series columns by value, bool ones by Yes or No.
type customFacet struct {
	Key   string `json:"key"`   // the URL parameter: "#genre"
	Title string `json:"title"` // the column's name
	col   customColumn
}

// customFacetsMax: the most custom columns the rail lists (browseQuery.fails
// has a bit for each).
const customFacetsMax = 40

// customFacetsOf are the catalog's custom columns the rail filters by.
func customFacetsOf(c *catalog) []customFacet {
	var out []customFacet
	for _, col := range c.customCols {
		switch col.Datatype {
		case "text", "enumeration", "series", "bool":
			out = append(out, customFacet{Key: "#" + col.Label, Title: col.Name, col: col})
		}
		if len(out) == customFacetsMax {
			break
		}
	}
	return out
}

// customFacetBit is facet k's bit in browseQuery.fails: after the fixed
// facets, the search text and the scope.
func customFacetBit(k int) uint64 { return 1 << (len(browseFacets) + 2 + k) }

// values are the book's values in the facet: what the rail counts.
func (f customFacet) values(b *catalogBook) []string {
	cell, ok := b.custom(f.col.ID)
	if !ok {
		return nil
	}
	if f.col.Datatype == "bool" {
		if cell.Num != 0 {
			return []string{"Yes"}
		}
		return []string{"No"}
	}
	return cell.Names
}

// matches: the book has one of the values wanted.
func (f customFacet) matches(b *catalogBook, want map[string]bool) bool {
	for _, v := range f.values(b) {
		if want[v] {
			return true
		}
	}
	return false
}

// customFacetsJSON lists the rail's custom facets for web/filter-rail.ts
// (templates/filter-rail.html).
func customFacetsJSON() string {
	facets := customFacetsOf(currentCatalog())
	if facets == nil {
		facets = []customFacet{}
	}
	return string(mustJSONBytes(facets))
}

// ---------------------------------------------------------------------------
// Sorting the grid
// ---------------------------------------------------------------------------

// customSortable: a column with one value per book, which the grid can
// sort by ("#pages"): not one of several values, nor comments.
func (c customColumn) customSortable() bool {
	if !c.inCatalog() {
		return false
	}
	return !(c.Datatype == "text" && c.Multiple)
}

// withCustomSorts is sorts with the catalog's sortable custom columns after.
func withCustomSorts(sorts []string) []string {
	out := slices.Clone(sorts)
	for _, c := range currentCatalog().customCols {
		if c.customSortable() {
			out = append(out, "#"+c.Label)
		}
	}
	return out
}

// sortLabel is a sort key's name: a custom column's is the column's.
func sortLabel(key string) string {
	if l, ok := sortLabels[key]; ok {
		return l
	}
	if c, ok := customSortColumn(currentCatalog(), key); ok {
		return c.Name
	}
	return key
}

// customSortColumn is the column a sort key ("#pages") names.
func customSortColumn(c *catalog, key string) (customColumn, bool) {
	label, ok := strings.CutPrefix(key, "#")
	if !ok {
		return customColumn{}, false
	}
	col, ok := customColumnByLabel(c.customCols, label)
	return col, ok && col.customSortable()
}

// customSortLess orders books by column col: numbers, ratings and dates
// highest (newest) first, as Rating and Published are; Yes before No; text
// A–Z; a series in reading order. Books without a value go last; equal
// ones by title (titles: the folded title keys).
func customSortLess(c *catalog, col customColumn, titles []string) func(a, b int32) int {
	books := c.books
	return func(a, b int32) int {
		x, hasX := books[a].custom(col.ID)
		y, hasY := books[b].custom(col.ID)
		switch {
		case !hasX && !hasY:
			return strings.Compare(titles[a], titles[b])
		case !hasX:
			return 1
		case !hasY:
			return -1
		}
		var n int
		switch col.Datatype {
		case "int", "float", "rating", "bool":
			n = cmpFloat(y.Num, x.Num)
		case "datetime":
			n = strings.Compare(y.Date, x.Date)
		case "series":
			n = cmp.Or(strings.Compare(textkey.Fold(strings.Join(x.Names, "")), textkey.Fold(strings.Join(y.Names, ""))), cmpFloat(x.Num, y.Num))
		default:
			n = strings.Compare(textkey.Fold(strings.Join(x.Names, "")), textkey.Fold(strings.Join(y.Names, "")))
		}
		return cmp.Or(n, strings.Compare(titles[a], titles[b]))
	}
}
