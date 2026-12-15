package main

// A dynamic shelf from what's on screen: the filter rail's choices, the
// category page's scope and the search text (browse.go, search.go), written
// as the Calibre search a dynamic shelf keeps (calibre_query.go). The user
// sees it, and its count, before saving, and can change it then or later.
//
// Each part becomes what Calibre would read the same way:
//
//	author / tag / series / publisher   authors:"=Name", one of several: (… or …)
//	lang                                languages:"=English" (the code's name)
//	format                              formats:"=EPUB"
//	rating (N stars or more)            rating:>=N
//	added (7d, 30d, 1y)                 date:>=7daysago, 30daysago, 365daysago
//	#column                             #genre:"=Fantasy"; a yes/no column: #read:yes
//	a category page                     its value, or its group's members, as a facet
//	a shelf                             vl:"Name", if it's a dynamic shelf that name finds
//	search words                        (title:w or authors:w or series:w or tags:w or publisher:w),
//	                                    the fields CalibreFast's search looks in; an ISBN as
//	                                    identifiers:"=isbn:…"; author:, tag:… as authors:, tags:…;
//	                                    -word as not (…)
//
// Reading status, and a shelf that isn't a dynamic one the user's vl: finds,
// are the user's own data, not the library's: they're left out, and the
// answer says so. Matching can differ a little: Calibre's "contains" finds a
// word inside another ("ring" in "string"), where CalibreFast's search
// matches short words at a word's start only.

import (
	"database/sql"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/iotku/CalibreFast/pkg/langcodes"
)

// cqQuote is v as a quoted Calibre search value, prefix being a match mode
// ("=" for exact, "" for contains). A contains value that would read as a
// mode (=, ~, \, true, false) is escaped with "\".
func cqQuote(prefix, v string) string {
	if prefix == "" && (strings.HasPrefix(v, "=") || strings.HasPrefix(v, "~") || strings.HasPrefix(v, `\`) ||
		strings.EqualFold(v, "true") || strings.EqualFold(v, "false")) {
		prefix = `\`
	}
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	if prefix == `\` {
		prefix = `\\` // the tokenizer reads \\ as one \, which the value keeps
	}
	return `"` + prefix + v + `"`
}

// cqAnyOf joins alternatives: "a", or "(a or b)".
func cqAnyOf(terms []string) string {
	switch len(terms) {
	case 0:
		return ""
	case 1:
		return terms[0]
	}
	return "(" + strings.Join(terms, " or ") + ")"
}

// browseCalibreFields: the rail's name facets, as Calibre's fields.
var browseCalibreFields = map[string]string{
	facetAuthor: "authors", facetTag: "tags", facetSeries: "series", facetPublisher: "publisher",
}

// browseToCalibreQuery writes params (the rail's, as /api/browse takes them)
// as a Calibre search, for owner's vl: names. leftOut names what couldn't be
// kept, for the user to see.
func browseToCalibreQuery(c *catalog, params url.Values, owner sql.NullInt64) (query string, leftOut []string) {
	var parts []string
	facet := func(f string, vals []string) string {
		var alts []string
		for _, v := range vals {
			switch f {
			case facetLang:
				name, ok := langcodes.DisplayName(v)
				if !ok {
					name = v
				}
				alts = append(alts, "languages:"+cqQuote("=", name))
			default:
				alts = append(alts, browseCalibreFields[f]+":"+cqQuote("=", v))
			}
		}
		return cqAnyOf(alts)
	}

	// The category page: its value, or its group's members.
	if f := params.Get(scopeParam); scopeCategories[f] != "" {
		_, members, _ := groups.resolve(scopeCategories[f], params.Get(scopeValueParam))
		if t := facet(f, members); t != "" {
			parts = append(parts, t)
		}
	}
	for _, f := range []string{facetAuthor, facetSeries, facetTag, facetPublisher, facetLang} {
		if t := facet(f, firstN(params[f], browseMaxValues)); t != "" {
			parts = append(parts, t)
		}
	}
	var formats []string
	for _, v := range firstN(params[facetFormat], browseMaxValues) {
		formats = append(formats, "formats:"+cqQuote("=", strings.ToUpper(strings.TrimPrefix(v, "."))))
	}
	if t := cqAnyOf(formats); t != "" {
		parts = append(parts, t)
	}
	if v := params.Get(facetRating); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 5 {
			parts = append(parts, "rating:>="+v)
		}
	}
	if v := params.Get(facetAdded); v != "" {
		days := map[string]string{"7d": "7", "30d": "30", "1y": "365"}[v]
		if days != "" {
			parts = append(parts, "date:>="+days+"daysago")
		}
	}
	for _, cf := range customFacetsOf(c) {
		var alts []string
		for _, v := range firstN(params[cf.Key], browseMaxValues) {
			if cf.col.Datatype == "bool" {
				alts = append(alts, cf.Key+":"+map[bool]string{true: "yes", false: "no"}[v == "Yes"])
			} else {
				alts = append(alts, cf.Key+":"+cqQuote("=", v))
			}
		}
		if t := cqAnyOf(alts); t != "" {
			parts = append(parts, t)
		}
	}
	if len(params[facetStatus]) > 0 {
		leftOut = append(leftOut, "reading status")
	}
	var vls []string
	for _, v := range firstN(params[facetShelf], browseMaxValues) {
		id, err := strconv.ParseInt(v, 10, 64)
		if name, ok := shelfAsVL(id, owner); err == nil && ok {
			vls = append(vls, "vl:"+cqQuote("", name))
		} else if !slices.Contains(leftOut, "shelves") {
			leftOut = append(leftOut, "shelves")
		}
	}
	if t := cqAnyOf(vls); t != "" {
		parts = append(parts, t)
	}
	parts = append(parts, searchToCalibre(params.Get("q"))...)
	return strings.Join(parts, " and "), leftOut
}

func firstN(vals []string, n int) []string { return vals[:min(len(vals), n)] }

// shelfAsVL: the name a vl: term finds shelf id by, for owner, when it's a
// dynamic shelf and that name finds this one (not one of the same name).
func shelfAsVL(id int64, owner sql.NullInt64) (string, bool) {
	var name string
	if err := appDB.QueryRow(`SELECT name FROM shelves WHERE id = ? AND query IS NOT NULL AND (owner_id = ? OR owner_id IS NULL)`, id, owner).Scan(&name); err != nil {
		return "", false
	}
	var found int64
	err := appDB.QueryRow(`SELECT id FROM shelves
		WHERE query IS NOT NULL AND (owner_id = ?1 OR owner_id IS NULL)
		  AND (name = ?2 COLLATE NOCASE OR (owner_id IS NULL AND calibre_name = ?2 COLLATE NOCASE))
		ORDER BY owner_id IS NULL, calibre_name IS NULL, id LIMIT 1`, owner, name).Scan(&found)
	return name, err == nil && found == id
}

// searchFieldCalibre: search.go's field prefixes, as Calibre's fields.
var searchFieldCalibre = map[searchField]string{
	fieldTitle: "title", fieldAuthor: "authors", fieldSeries: "series", fieldTag: "tags", fieldPublisher: "publisher",
}

// searchToCalibre writes search text (search.go's syntax) as Calibre terms.
func searchToCalibre(q string) []string {
	var out []string
	for _, t := range parseSearch(q) {
		var term string
		switch t.field {
		case fieldAny:
			if t.isbn != "" {
				term = "identifiers:" + cqQuote("=", "isbn:"+t.isbn)
				break
			}
			var alts []string
			for _, f := range []string{"title", "authors", "series", "tags", "publisher"} {
				alts = append(alts, f+":"+cqQuote("", t.raw))
			}
			term = cqAnyOf(alts)
		case fieldTitle, fieldAuthor, fieldSeries, fieldTag, fieldPublisher:
			term = searchFieldCalibre[t.field] + ":" + cqQuote("", t.raw)
		case fieldLang:
			term = "languages:" + cqQuote("", t.raw)
		case fieldFormat:
			term = "formats:" + cqQuote("=", strings.ToUpper(strings.TrimPrefix(t.raw, ".")))
		case fieldISBN:
			v := normalizeISBN(t.raw)
			if v == "" {
				v = searchDigits(t.raw)
			}
			term = "identifiers:" + cqQuote("=", "isbn:"+v)
		case fieldRating:
			term = ratingToCalibre(t.raw)
		case fieldCustom:
			// The same syntax: #genre:fantasy, "=Fantasy", yes, >300, 2024-03, true.
			v := t.raw
			if strings.ContainsAny(v, " \t()\"") {
				v = `"` + strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), `"`, `\"`) + `"`
			}
			term = "#" + t.custom + ":" + v
		}
		if term == "" {
			continue
		}
		if t.neg {
			term = "not " + term
		}
		out = append(out, term)
	}
	return out
}

// ratingToCalibre: search.go's rating:4 (4 stars or more), rating:=4.5
// (exactly), rating:0 (unrated).
func ratingToCalibre(raw string) string {
	exact := strings.HasPrefix(raw, "=")
	f, err := strconv.ParseFloat(strings.TrimPrefix(raw, "="), 64)
	switch {
	case err != nil || f < 0 || f > 5:
		return ""
	case f == 0:
		return "rating:false"
	case exact:
		return "rating:=" + strconv.FormatFloat(f, 'f', -1, 64)
	}
	return "rating:>=" + strconv.FormatFloat(f, 'f', -1, 64)
}

// browseShelfName suggests a name: the category page's value, else the
// search text, else the only filter value.
func browseShelfName(params url.Values) string {
	if v := params.Get(scopeValueParam); v != "" && scopeCategories[params.Get(scopeParam)] != "" {
		return v
	}
	if v := strings.TrimSpace(params.Get("q")); v != "" {
		return v
	}
	var only string
	for _, f := range []string{facetAuthor, facetSeries, facetTag, facetPublisher} {
		for _, v := range params[f] {
			if only != "" {
				return ""
			}
			only = v
		}
	}
	return only
}

// shelfFromBrowseHandler answers GET /api/shelves/from-browse?<the rail's
// params>: the search a dynamic shelf of them would keep, a name for it,
// what was left out, and how many books it finds now (or why it can't be
// used: too long, say).
func shelfFromBrowseHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	params := r.URL.Query()
	owner := sql.NullInt64{Int64: u.ID, Valid: true}
	q, leftOut := browseToCalibreQuery(currentCatalog(), params, owner)
	if leftOut == nil {
		leftOut = []string{}
	}
	res := map[string]any{"query": q, "name": truncateRunes(browseShelfName(params), maxShelfName), "left_out": leftOut}
	if q == "" {
		res["error"] = "choose a filter or search first"
	} else if clean, err := cleanShelfQuery(q, owner, ""); err != nil {
		res["error"] = err.Error()
	} else if cq, err := compileShelfQuery(clean, owner, ""); err == nil {
		res["count"] = len(evalCalibreQuery(currentCatalog(), cq))
	}
	writeJSON(w, http.StatusOK, res)
}
