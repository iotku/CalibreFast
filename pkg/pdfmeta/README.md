# pdfmeta

`import "github.com/iotku/CalibreFast/pkg/pdfmeta"`

Reads a PDF's page count and document information (title, author, subject,
keywords, creation date) without reading its pages. It goes from the
cross-reference table at the end of the file straight to the few objects it
needs, so a PDF of several gigabytes takes little time and memory. Standard
library only.

| Function | What it does |
| --- | --- |
| `Inspect(r, size)` | `Info{PageCount, Title, Author, Subject, Keywords, CreationDate}` from an `io.ReaderAt` of `size` bytes. |
| `InspectReadSeeker(rs)` | The same from an `io.ReadSeeker`, such as an uploaded file. It moves the read position. |
| `PageCount(r, size)` | Only the page count; an error when the file doesn't say. |

## Usage

```go
f, err := os.Open("book.pdf")
if err != nil { ... }
defer f.Close()
fi, err := f.Stat()
if err != nil { ... }

info, err := pdfmeta.Inspect(f, fi.Size())
if errors.Is(err, pdfmeta.ErrNotPDF) { ... }
fmt.Println(info.PageCount, info.Title, info.Author)
```

Errors: `ErrNotPDF` (no `%PDF-` in the first 1024 bytes), `ErrNoXRef` (no
usable `startxref` in the last 64 KiB), `ErrInvalidXRef` and
`ErrLimitReached`. Test for them with `errors.Is`.

## Limits

- `Inspect` leaves a field empty, and `PageCount` 0, when it can't read it:
  check for 0 rather than relying on the error.
- The page count is the one the page tree's root states (`/Count`); the pages
  aren't counted.
- An encrypted PDF gives its page count but no text fields.
- `CreationDate` is the PDF's own string (`D:20190105112403+05'30'`).
  `opf.ParseAnyDate` in `pkg/opf` reads it.
- Keywords are split at commas and semicolons, not at spaces.
- A damaged cross-reference table isn't rebuilt by searching the file.
- Files are untrusted, so what is read is bounded: 1 MiB for an object,
  32 MiB and 1,000,000 entries for a cross-reference table, 16 MiB for a
  cross-reference stream, 8 MiB for an object stream (both after inflating).
