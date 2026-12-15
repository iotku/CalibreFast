package opf

import (
	"path/filepath"
	"testing"
)

// A custom column's <meta> survives writing and reading, with the keys
// Calibre wrote and a changed value.
func TestUserMetadataRoundTrip(t *testing.T) {
	m := Metadata{Title: "T", Meta: []Meta{
		{Name: "calibre:rating", Content: "8"},
		{Name: UserMetadataPrefix + "genre", Content: `{"rec_index": 22, "is_multiple": {"ui_to_list": ","}, "#value#": ["Sea"], "#extra#": null}`},
	}}
	um := m.UserMetadata("genre")
	um["#value#"] = []string{"Sea", "Whales & <Co>"}
	if err := m.SetUserMetadata("genre", um); err != nil {
		t.Fatal(err)
	}
	if err := m.SetUserMetadata("read", map[string]any{"datatype": "bool", "#value#": true}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "metadata.opf")
	if err := Write(&Package{Metadata: m}, path, ""); err != nil {
		t.Fatal(err)
	}
	p, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := p.Metadata.UserMetadata("genre")
	if got["rec_index"] != float64(22) || got["is_multiple"].(map[string]any)["ui_to_list"] != "," {
		t.Errorf("keys lost: %v", got)
	}
	if v := got["#value#"].([]any); len(v) != 2 || v[1] != "Whales & <Co>" {
		t.Errorf("value %v", got["#value#"])
	}
	if p.Metadata.UserMetadata("read")["#value#"] != true {
		t.Errorf("read %v", p.Metadata.UserMetadata("read"))
	}
	if p.Metadata.GetMeta("calibre:rating") != "8" || len(p.Metadata.Meta) != 3 {
		t.Errorf("metas %v", p.Metadata.Meta)
	}
	if (&Metadata{}).UserMetadata("none") != nil {
		t.Error("a column with no <meta>")
	}
}

func TestCustomValueEmpty(t *testing.T) {
	for v, want := range map[*CustomValue]bool{
		{}:                                 true,
		{Values: []string{" ", ""}}:        true,
		{Value: "  "}:                      true,
		{Values: []string{"a"}}:            false,
		{Value: "false"}:                   false,
		{Values: []string{""}, Index: "2"}: true,
	} {
		if v.Empty() != want {
			t.Errorf("%+v: %v", *v, !want)
		}
	}
}
