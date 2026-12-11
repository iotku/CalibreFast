// Package bookdiff compares two copies of a book, to tell close duplicates
// apart: which files inside an EPUB differ (by the zip's own sizes and
// CRC-32s, nothing decompressed), which package metadata fields, which
// cover, and where the text differs, word by word.
//
// [Text] compares any two texts split into sections, so PDFs use it too:
// their text is read in the browser with pdf.js (Go has no reliable PDF
// text extraction) and handed to it, the way package isbn takes a PDF's
// pages.
//
// Every EPUB is hostile: entries are read with size limits, and nothing
// read is anything but data.
package bookdiff
