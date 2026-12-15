package opf

import (
	"encoding/json"
	"strings"
)

// Custom columns. Calibre writes each of a library's custom columns into a
// book's metadata.opf as
//
//	<meta name="calibre:user_metadata:#label" content="{…JSON…}"/>
//
// where the JSON is the column's definition (its datatype, display
// settings, …) with the book's value under "#value#" and, for a series
// column, the book's number in it under "#extra#". Calibre reads these back
// when it rebuilds a library from its OPFs, so a change keeps every key it
// doesn't understand.

// UserMetadataPrefix starts the name of a custom column's <meta>.
const UserMetadataPrefix = "calibre:user_metadata:#"

// CustomValue is one custom column's value for a book, as the editor sends
// it and the edit log keeps it. Which field holds it depends on the
// column's datatype; a value with nothing in it clears the column.
type CustomValue struct {
	// Values: text, enumeration and series columns: the name(s), in order
	// (one unless the column takes several).
	Values []string `json:"values,omitempty"`
	// Value: int, float, rating (0–10 half-stars), bool ("true", "false"),
	// datetime and comments columns.
	Value string `json:"value,omitempty"`
	// Index: a series column's number for the book ("2", "2.5").
	Index string `json:"index,omitempty"`
}

// Empty reports whether v clears the column.
func (v CustomValue) Empty() bool {
	for _, s := range v.Values {
		if strings.TrimSpace(s) != "" {
			return false
		}
	}
	return strings.TrimSpace(v.Value) == ""
}

// UserMetadata returns the JSON object of the column labelled label
// (without "#"), nil if the OPF has none or it isn't a JSON object.
func (m *Metadata) UserMetadata(label string) map[string]any {
	raw := m.GetMeta(UserMetadataPrefix + label)
	if raw == "" {
		return nil
	}
	var v map[string]any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil
	}
	return v
}

// SetUserMetadata replaces the column's <meta> with v, in place, or adds
// it at the end.
func (m *Metadata) SetUserMetadata(label string, v map[string]any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	name := UserMetadataPrefix + label
	for i := range m.Meta {
		if m.Meta[i].Name == name {
			m.Meta[i].Content = string(data)
			return nil
		}
	}
	m.Meta = append(m.Meta, Meta{Name: name, Content: string(data)})
	return nil
}
