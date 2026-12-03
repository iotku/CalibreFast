package main

// OPDS 1.2 feeds (Atom) and the OpenSearch description, as encoding/xml
// structs: every value is escaped by the encoder, so book metadata (which
// is attacker-controlled) can't break out of its element. See opds.go.

import (
	"encoding/xml"
	"net/http"
)

const (
	opdsNavType = "application/atom+xml;profile=opds-catalog;kind=navigation"
	opdsAcqType = "application/atom+xml;profile=opds-catalog;kind=acquisition"
	opdsOSType  = "application/opensearchdescription+xml"

	relAcquisition = "http://opds-spec.org/acquisition"
	relImage       = "http://opds-spec.org/image"
	relThumbnail   = "http://opds-spec.org/image/thumbnail"
)

type atomFeed struct {
	XMLName   xml.Name `xml:"feed"`
	Xmlns     string   `xml:"xmlns,attr"`
	XmlnsDC   string   `xml:"xmlns:dc,attr"`
	XmlnsOPDS string   `xml:"xmlns:opds,attr"`
	XmlnsOS   string   `xml:"xmlns:opensearch,attr"`

	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Updated string      `xml:"updated"`
	Author  atomPerson  `xml:"author"`
	Links   []atomLink  `xml:"link"`
	Total   int         `xml:"opensearch:totalResults,omitempty"`
	PerPage int         `xml:"opensearch:itemsPerPage,omitempty"`
	Start   int         `xml:"opensearch:startIndex,omitempty"`
	Entries []atomEntry `xml:"entry"`
}

type atomPerson struct {
	Name string `xml:"name"`
	URI  string `xml:"uri,omitempty"`
}

type atomLink struct {
	Rel   string `xml:"rel,attr,omitempty"`
	Href  string `xml:"href,attr"`
	Type  string `xml:"type,attr,omitempty"`
	Title string `xml:"title,attr,omitempty"`
}

type atomText struct {
	Type string `xml:"type,attr,omitempty"`
	Body string `xml:",chardata"`
}

type atomCategory struct {
	Term  string `xml:"term,attr"`
	Label string `xml:"label,attr,omitempty"`
}

type atomEntry struct {
	Title      string         `xml:"title"`
	ID         string         `xml:"id"`
	Updated    string         `xml:"updated"`
	Authors    []atomPerson   `xml:"author"`
	Issued     string         `xml:"dc:issued,omitempty"`
	Language   []string       `xml:"dc:language,omitempty"`
	Categories []atomCategory `xml:"category"`
	Summary    *atomText      `xml:"summary,omitempty"`
	Content    *atomText      `xml:"content,omitempty"`
	Links      []atomLink     `xml:"link"`
}

func newAtomFeed(id, title, updated string) *atomFeed {
	return &atomFeed{
		Xmlns:     "http://www.w3.org/2005/Atom",
		XmlnsDC:   "http://purl.org/dc/terms/",
		XmlnsOPDS: "http://opds-spec.org/2010/catalog",
		XmlnsOS:   "http://a9.com/-/spec/opensearch/1.1/",
		ID:        id,
		Title:     title,
		Updated:   updated,
		Author:    atomPerson{Name: "CalibreFast"},
	}
}

type openSearchDescription struct {
	XMLName        xml.Name      `xml:"OpenSearchDescription"`
	Xmlns          string        `xml:"xmlns,attr"`
	ShortName      string        `xml:"ShortName"`
	Description    string        `xml:"Description"`
	InputEncoding  string        `xml:"InputEncoding"`
	OutputEncoding string        `xml:"OutputEncoding"`
	URL            openSearchURL `xml:"Url"`
}

type openSearchURL struct {
	Type     string `xml:"type,attr"`
	Template string `xml:"template,attr"`
}

// writeXML writes v as an XML document.
func writeXML(w http.ResponseWriter, contentType string, v any) {
	out, err := xml.MarshalIndent(v, "", " ")
	if err != nil {
		http.Error(w, "could not build the feed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(out)
}
