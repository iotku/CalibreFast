# bookdiff

`import "github.com/iotku/CalibreFast/pkg/bookdiff"`

Compares two copies of a book, to tell close duplicates apart before a merge.

| Function | What it does |
| --- | --- |
| `EPUB(a, b, opts)` | Every file inside both EPUBs (same, changed, only in one; by the zip's sizes and CRC-32s, nothing decompressed), sorted by kind (text, cover, image, style, font, package, Calibre's bookmarks); the package metadata fields that differ; each one's cover; and the spine text compared word by word. |
| `Text(a, b, opts)` | Two texts, each a list of sections (chapters, pages), compared word by word (Myers' O(ND) diff, after the common start and end are set aside). Whitespace, ligatures, curly quotes, soft hyphens and section breaks don't count. Past `MaxEdits` differing words it gives up and estimates the share of words in common. |
| `(*EPUBDiff).Verdict(la, lb)` | One line: "Same text; B has Calibre bookmarks; different cover". |
| `(*EPUBDiff).Tags(la, lb)` | The same as a few words a tag, for each file: B's say how it differs from A ("Same text as A", "Different cover", "120 fewer words than A"); A's only what it has more of, and how many fewer words it has ("Calibre bookmarks", "120 more words than B"). |

```go
d, err := bookdiff.EPUB("a.epub", "b.epub", bookdiff.DefaultTextOptions)
fmt.Println(d.Verdict("A", "B"))
```

`QuickTextOptions` (300 edits, no hunks) is for a verdict while a page loads.

## Limits

Package documents up to 16 MB, text documents up to 8 MB each and 64 MB in
all, 20,000 files. A comparison of two very different texts uses memory in
proportion to the square of `MaxEdits` (about 36 MB at the default 3,000).
