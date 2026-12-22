package main

// OPDS 1.2 catalog at /opds, for reading apps (KOReader above all; also
// Moon+ Reader, Thorium, Panels…): browse the library, search it, and
// download books. docs/OPDS.md.
//
// Built for KOReader's Progress sync: a book is downloaded exactly as it is
// in the library, under its library file name (serveBookFile), and its
// partial MD5 is noted as it goes (noteDownload), so the copy on the device
// is matched to the library book on its first sync (kosync_digest.go).
//
// Devices sign in with the username and the sync key (opds_auth.go). Every
// route here only reads, and only books the user could read on the web.
// Feeds come from the in-memory catalog; author and series names are the
// catalog's, already as readers see them (Calibre's "|" turned back to ",").

import (
	"cmp"
	"database/sql"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	opdsPerPage     = 50  // books per acquisition feed page
	opdsNavPerPage  = 100 // authors or series per navigation page
	opdsMaxSearchQ  = 200
	opdsFinishedPct = 0.97 // as the web readers mark a book finished
)

// ---- building feeds -----------------------------------------------------------

// opdsCtx carries what every feed of one request needs.
type opdsCtx struct {
	r    *http.Request
	base string // https://host, for absolute links (some apps need them)
	cat  *catalog
	now  string
}

func newOPDSCtx(r *http.Request) *opdsCtx {
	return &opdsCtx{r: r, base: baseURL(r), cat: currentCatalog(), now: time.Now().UTC().Format(time.RFC3339)}
}

func (o *opdsCtx) url(path string) string { return o.base + path }

func (o *opdsCtx) feed(path, title string) *atomFeed {
	f := newAtomFeed("urn:calibrefast:opds:"+path, title, o.now)
	f.Links = []atomLink{
		{Rel: "start", Href: o.url("/opds"), Type: opdsNavType, Title: "Library"},
		{Rel: "search", Href: o.url("/opds/search.xml"), Type: opdsOSType, Title: "Search"},
	}
	return f
}

// navEntry links to another feed.
func (o *opdsCtx) navEntry(title, path, note, kind string) atomEntry {
	e := atomEntry{
		Title:   title,
		ID:      "urn:calibrefast:opds:" + path,
		Updated: o.now,
		Links:   []atomLink{{Rel: "subsection", Href: o.url(path), Type: kind}},
	}
	if note != "" {
		e.Content = &atomText{Type: "text", Body: note}
	}
	return e
}

// page is the request's page number, from 1.
func opdsPage(r *http.Request) int {
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	return max(p, 1)
}

// paginate adds the paging links and counts to f for page of total items,
// per to a page, and returns the slice bounds of that page.
func (o *opdsCtx) paginate(f *atomFeed, path, kind string, page, total, per int) (from, to int) {
	from = min((page-1)*per, total)
	to = min(from+per, total)
	at := func(p int) string {
		u := url.URL{Path: path}
		q := o.r.URL.Query()
		q.Set("page", strconv.Itoa(p))
		u.RawQuery = q.Encode()
		return o.url(u.String())
	}
	f.Links = append(f.Links, atomLink{Rel: "self", Href: at(page), Type: kind})
	if page > 1 {
		f.Links = append(f.Links, atomLink{Rel: "first", Href: at(1), Type: kind}, atomLink{Rel: "previous", Href: at(page - 1), Type: kind})
	}
	if to < total {
		f.Links = append(f.Links, atomLink{Rel: "next", Href: at(page + 1), Type: kind})
	}
	f.Total, f.PerPage, f.Start = total, per, from+1
	return from, to
}

// opdsMIME is the media type a reading app expects for a format.
func opdsMIME(format string) string {
	switch format {
	case "epub":
		return "application/epub+zip"
	case "kepub":
		return "application/kepub+zip"
	case "pdf":
		return "application/pdf"
	case "mobi", "prc":
		return "application/x-mobipocket-ebook"
	case "azw3", "azw":
		return "application/vnd.amazon.ebook"
	case "cbz":
		return "application/vnd.comicbook+zip"
	case "cbr":
		return "application/vnd.comicbook-rar"
	case "fb2":
		return "application/x-fictionbook+xml"
	case "djvu":
		return "image/vnd.djvu"
	case "txt":
		return "text/plain"
	case "rtf":
		return "application/rtf"
	case "docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	}
	return "application/octet-stream"
}

// atomTime turns Calibre's "2024-01-02 03:04:05.678+00:00" into RFC 3339.
func atomTime(s, fallback string) string {
	for _, layout := range []string{"2006-01-02 15:04:05.999999-07:00", "2006-01-02 15:04:05-07:00", time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format(time.RFC3339)
		}
	}
	return fallback
}

// bookEntries makes acquisition entries for the catalog slots, with their
// descriptions (one query for the page).
func (o *opdsCtx) bookEntries(slots []int32) []atomEntry {
	ids := make([]int64, len(slots))
	for i, s := range slots {
		ids[i] = o.cat.books[s].ID
	}
	descs := bookDescriptions(ids)
	out := make([]atomEntry, 0, len(slots))
	for _, s := range slots {
		b := &o.cat.books[s]
		e := atomEntry{
			Title:   b.Title,
			ID:      "urn:uuid:" + b.UUID,
			Updated: atomTime(b.LastModified, o.now),
		}
		for _, a := range b.AuthorIDs {
			e.Authors = append(e.Authors, atomPerson{Name: o.cat.authorNames[a], URI: o.url("/opds/authors/" + strconv.Itoa(int(a)))})
		}
		if len(b.PubDate) >= 4 && !strings.HasPrefix(b.PubDate, "0101") {
			e.Issued = b.PubDate[:min(len(b.PubDate), 10)]
		}
		for _, l := range b.LangIDs {
			if code := o.cat.langCodes[l]; code != "" {
				e.Language = append(e.Language, code)
			}
		}
		for _, t := range b.TagIDs {
			if name := o.cat.tagNames[t]; name != "" {
				e.Categories = append(e.Categories, atomCategory{Term: name, Label: name})
			}
		}
		if b.Series != 0 {
			e.Summary = &atomText{Type: "text", Body: "Book " + strconv.FormatFloat(b.SeriesIndex, 'f', -1, 64) + " of " + o.cat.seriesNames[b.Series]}
		}
		if d := descs[b.ID]; d != "" {
			e.Content = &atomText{Type: "html", Body: d} // sanitized; escaped again by the encoder
		}
		if b.HasCover {
			e.Links = append(e.Links,
				atomLink{Rel: relImage, Href: o.url("/opds/cover/" + url.PathEscape(b.UUID)), Type: "image/jpeg"},
				atomLink{Rel: relThumbnail, Href: o.url("/opds/thumb/" + url.PathEscape(b.UUID)), Type: "image/jpeg"})
		}
		for _, f := range b.Formats {
			e.Links = append(e.Links, atomLink{
				Rel:   relAcquisition,
				Href:  o.url("/opds/download/" + url.PathEscape(b.UUID) + "/" + url.PathEscape(f)),
				Type:  opdsMIME(f),
				Title: strings.ToUpper(f),
			})
		}
		out = append(out, e)
	}
	return out
}

// bookDescriptions: the books' descriptions, sanitized as the book page does.
func bookDescriptions(ids []int64) map[int64]string {
	out := map[int64]string{}
	if calibreDB == nil || len(ids) == 0 {
		return out
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := calibreDB.Query(`SELECT book, text FROM comments WHERE book IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var text sql.NullString
		if rows.Scan(&id, &text) == nil && text.Valid {
			out[id] = sanitizeDescription(text.String)
		}
	}
	_ = rows.Err()
	return out
}

// writeBooks writes an acquisition feed of a page of slots.
func (o *opdsCtx) writeBooks(w http.ResponseWriter, path, title string, slots []int32) {
	f := o.feed(path, title)
	from, to := o.paginate(f, path, opdsAcqType, opdsPage(o.r), len(slots), opdsPerPage)
	f.Entries = o.bookEntries(slots[from:to])
	writeXML(w, opdsAcqType+";charset=utf-8", f)
}

// ---- feeds --------------------------------------------------------------------

// GET /opds: where to start.
func opdsRoot(w http.ResponseWriter, r *http.Request, u *User) {
	o := newOPDSCtx(r)
	f := o.feed("/opds", SiteTitle)
	f.Links = append(f.Links, atomLink{Rel: "self", Href: o.url("/opds"), Type: opdsNavType})
	f.Entries = append(f.Entries, o.navEntry("Recently added", "/opds/new", "The newest books in the library", opdsAcqType))
	if u != nil {
		f.Entries = append(f.Entries, o.navEntry("Continue reading", "/opds/reading", "Books you're partway through, here or on a device", opdsAcqType))
	}
	f.Entries = append(f.Entries,
		o.navEntry("Shelves", "/opds/shelves", "", opdsNavType),
		o.navEntry("Authors", "/opds/authors", "", opdsNavType),
		o.navEntry("Series", "/opds/series", "", opdsNavType),
	)
	writeXML(w, opdsNavType+";charset=utf-8", f)
}

// GET /opds/new: the library, newest added first.
func opdsNew(w http.ResponseWriter, r *http.Request, _ *User) {
	o := newOPDSCtx(r)
	o.writeBooks(w, "/opds/new", "Recently added", latestOrder(o.cat, sortByAdded))
}

// GET /opds/reading: the user's books in progress, last read first, but for
// those they marked finished or dropped.
func opdsReading(w http.ResponseWriter, r *http.Request, u *User) {
	o := newOPDSCtx(r)
	if u == nil {
		o.writeBooks(w, "/opds/reading", "Continue reading", nil)
		return
	}
	marks, _, err := userStatuses(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	done := map[string]bool{}
	for _, uuid := range slices.Concat(marks.Finished, marks.Dropped) {
		done[uuid] = true
	}
	type read struct {
		slot int32
		at   int64
	}
	var reads []read
	for uuid, p := range latestProgress(u.ID, "") {
		if p.Percent >= opdsFinishedPct || done[uuid] {
			continue
		}
		if i, ok := o.cat.byUUID[uuid]; ok && !o.cat.books[i].Removed {
			reads = append(reads, read{i, p.UpdatedAt})
		}
	}
	slices.SortFunc(reads, func(a, b read) int { return cmp.Compare(b.at, a.at) })
	slots := make([]int32, len(reads))
	for i, x := range reads {
		slots[i] = x.slot
	}
	o.writeBooks(w, "/opds/reading", "Continue reading", slots)
}

// GET /opds/shelves: the shelves the user can see.
func opdsShelves(w http.ResponseWriter, r *http.Request, u *User) {
	o := newOPDSCtx(r)
	mine, global, err := listShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	member, err := listMemberShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	f := o.feed("/opds/shelves", "Shelves")
	f.Links = append(f.Links, atomLink{Rel: "self", Href: o.url("/opds/shelves"), Type: opdsNavType})
	seen := map[int64]bool{}
	for _, list := range [][]Shelf{mine, member, global} {
		for _, s := range list {
			if seen[s.ID] {
				continue
			}
			seen[s.ID] = true
			f.Entries = append(f.Entries, o.navEntry(s.Name, "/opds/shelves/"+itoa(s.ID), s.Description, opdsAcqType))
		}
	}
	writeXML(w, opdsNavType+";charset=utf-8", f)
}

// GET /opds/shelves/{id}: a shelf's books, as arranged.
func opdsShelf(w http.ResponseWriter, r *http.Request, u *User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s, err := getShelf(id)
	if err != nil || !s.canView(u) {
		http.NotFound(w, r)
		return
	}
	entries, err := liveShelfEntriesFor(nil, []int64{id}, true)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	o := newOPDSCtx(r)
	var slots []int32
	for _, b := range entries[id] {
		if b.SeriesCard != nil || b.Placeholder != nil {
			continue // a whole series, or a book not in the library
		}
		if i, ok := o.cat.byUUID[b.UUID]; ok && !o.cat.books[i].Removed {
			slots = append(slots, i)
		}
	}
	o.writeBooks(w, "/opds/shelves/"+itoa(id), s.Name, slots)
}

// named is an author or series with how many books it has.
type named struct {
	id    int32
	name  string
	sort  string
	count int
}

// namesOf counts the live books of each author or series, sorted by name.
func namesOf(c *catalog, ids func(*catalogBook) []int32, names, sorts map[int32]string) []named {
	count := map[int32]int{}
	for i := range c.books {
		if b := &c.books[i]; !b.Removed {
			for _, id := range ids(b) {
				count[id]++
			}
		}
	}
	out := make([]named, 0, len(count))
	for id, n := range count {
		s := sorts[id]
		if s == "" {
			s = names[id]
		}
		out = append(out, named{id: id, name: names[id], sort: strings.ToLower(s), count: n})
	}
	slices.SortFunc(out, func(a, b named) int { return cmp.Or(strings.Compare(a.sort, b.sort), cmp.Compare(a.id, b.id)) })
	return out
}

func (o *opdsCtx) writeNames(w http.ResponseWriter, path, title string, list []named) {
	f := o.feed(path, title)
	from, to := o.paginate(f, path, opdsNavType, opdsPage(o.r), len(list), opdsNavPerPage)
	for _, n := range list[from:to] {
		note := strconv.Itoa(n.count) + " books"
		if n.count == 1 {
			note = "1 book"
		}
		f.Entries = append(f.Entries, o.navEntry(n.name, path+"/"+strconv.Itoa(int(n.id)), note, opdsAcqType))
	}
	writeXML(w, opdsNavType+";charset=utf-8", f)
}

// GET /opds/authors: every author, A–Z by sort name.
func opdsAuthors(w http.ResponseWriter, r *http.Request, _ *User) {
	o := newOPDSCtx(r)
	o.writeNames(w, "/opds/authors", "Authors",
		namesOf(o.cat, func(b *catalogBook) []int32 { return b.AuthorIDs }, o.cat.authorNames, o.cat.authorSorts))
}

// GET /opds/series: every series, A–Z.
func opdsSeriesList(w http.ResponseWriter, r *http.Request, _ *User) {
	o := newOPDSCtx(r)
	o.writeNames(w, "/opds/series", "Series", namesOf(o.cat, func(b *catalogBook) []int32 {
		if b.Series == 0 {
			return nil
		}
		return []int32{b.Series}
	}, o.cat.seriesNames, nil))
}

// pathInt32 is the {id} path value, or false.
func pathInt32(r *http.Request) (int32, bool) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 32)
	return int32(n), err == nil && n > 0
}

// GET /opds/authors/{id}: an author's books, by series then title.
func opdsAuthor(w http.ResponseWriter, r *http.Request, _ *User) {
	o := newOPDSCtx(r)
	id, ok := pathInt32(r)
	name, known := o.cat.authorNames[id]
	if !ok || !known {
		http.NotFound(w, r)
		return
	}
	var slots []int32
	for i := range o.cat.books {
		if b := &o.cat.books[i]; !b.Removed && slices.Contains(b.AuthorIDs, id) {
			slots = append(slots, int32(i))
		}
	}
	slices.SortStableFunc(slots, func(a, b int32) int {
		x, y := &o.cat.books[a], &o.cat.books[b]
		return cmp.Or(
			strings.Compare(strings.ToLower(o.cat.seriesNames[x.Series]), strings.ToLower(o.cat.seriesNames[y.Series])),
			cmp.Compare(x.SeriesIndex, y.SeriesIndex),
			strings.Compare(strings.ToLower(x.Sort), strings.ToLower(y.Sort)))
	})
	o.writeBooks(w, "/opds/authors/"+strconv.Itoa(int(id)), name, slots)
}

// GET /opds/series/{id}: a series' books in order.
func opdsSeries(w http.ResponseWriter, r *http.Request, _ *User) {
	o := newOPDSCtx(r)
	id, ok := pathInt32(r)
	name, known := o.cat.seriesNames[id]
	if !ok || !known {
		http.NotFound(w, r)
		return
	}
	var slots []int32
	for i := range o.cat.books {
		if b := &o.cat.books[i]; !b.Removed && b.Series == id {
			slots = append(slots, int32(i))
		}
	}
	slices.SortStableFunc(slots, func(a, b int32) int {
		return cmp.Compare(o.cat.books[a].SeriesIndex, o.cat.books[b].SeriesIndex)
	})
	o.writeBooks(w, "/opds/series/"+strconv.Itoa(int(id)), name, slots)
}

// GET /opds/search.xml: how to search (OpenSearch).
func opdsSearchDescription(w http.ResponseWriter, r *http.Request, _ *User) {
	writeXML(w, opdsOSType+";charset=utf-8", openSearchDescription{
		Xmlns:          "http://a9.com/-/spec/opensearch/1.1/",
		ShortName:      SiteTitle,
		Description:    "Search the library by title, author, series or tag",
		InputEncoding:  "UTF-8",
		OutputEncoding: "UTF-8",
		URL:            openSearchURL{Type: opdsAcqType, Template: baseURL(r) + "/opds/search?q={searchTerms}"},
	})
}

// GET /opds/search?q=…: the web search's results, best first.
func opdsSearch(w http.ResponseWriter, r *http.Request, _ *User) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > opdsMaxSearchQ {
		q = q[:opdsMaxSearchQ]
	}
	o := newOPDSCtx(r)
	if q == "" {
		o.writeBooks(w, "/opds/search", "Search", nil)
		return
	}
	res, err := runSearch(r.Context(), q)
	if err != nil {
		http.Error(w, "search failed", http.StatusServiceUnavailable)
		return
	}
	if res.ix.cat != o.cat {
		o.cat = res.ix.cat // the slots are this catalog's
	}
	o.writeBooks(w, "/opds/search", "Search: "+q, res.slots)
}

// ---- files --------------------------------------------------------------------

// opdsBook is the live catalog book at the {uuid} path value.
func opdsBook(r *http.Request) (catalogBook, bool) {
	uuid := r.PathValue("uuid")
	if !isSafeUUIDComponent(uuid) {
		return catalogBook{}, false
	}
	return currentCatalog().lookup(uuid)
}

// GET /opds/download/{uuid}/{format}: the file, as /download/ sends it.
func opdsDownload(w http.ResponseWriter, r *http.Request, _ *User) {
	b, ok := opdsBook(r)
	format := strings.ToLower(r.PathValue("format"))
	if !ok || !slices.Contains(b.Formats, format) {
		http.NotFound(w, r)
		return
	}
	dir, err := resolveBookPath(b.UUID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	serveBookFile(w, r, b.UUID, dir, format)
}

// GET /opds/cover/{uuid} and /opds/thumb/{uuid}: as /cover/ and /cover-thumb/.
func opdsCover(thumb bool) func(http.ResponseWriter, *http.Request, *User) {
	return func(w http.ResponseWriter, r *http.Request, _ *User) {
		b, ok := opdsBook(r)
		if !ok {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		if thumb {
			r2.URL.Path = "/cover-thumb/" + b.UUID
			coverThumbHandler(w, r2)
		} else {
			r2.URL.Path = "/cover/" + b.UUID
			coverHandler(w, r2)
		}
	}
}
