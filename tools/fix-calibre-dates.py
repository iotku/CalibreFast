#!/usr/bin/env python3
"""Repair dates in a Calibre metadata.db that Calibre itself can't open.

Calibre's fast date parser (calibre/db/tables.py c_parse) fails the whole
library on a books.timestamp, pubdate or last_modified it can split into
fields but that isn't a real date: "ValueError: hour must be in 0..23, not 24".
Older CalibreFast versions could store such a value as the book file gave it
(ISO 8601's end-of-day "2009-11-24T24:00:00Z").

Usage (close Calibre and stop CalibreFast first; a backup is made):
    python3 -I tools/fix-calibre-dates.py "/path/to/Library/metadata.db"         # report only
    python3 -I tools/fix-calibre-dates.py "/path/to/Library/metadata.db" --fix   # repair
"""
import datetime
import re
import shutil
import sqlite3
import sys

NO_DATE = "0101-01-01 00:00:00+00:00"
FIELDS = re.compile(r"^\s*(\d{4}).(\d{2}).(\d{2}).(\d{2}).(\d{2}).(\d{2})")


def repaired(val):
    """None if Calibre reads val fine, else the value to store instead."""
    if not isinstance(val, str):
        return None
    s = val.strip()
    if len(s) < 19:  # Calibre's fast parser skips these; its fallback copes
        return None
    m = FIELDS.match(s)
    if not m:
        return None
    y, mo, d, h, mi, sec = map(int, m.groups())
    try:
        datetime.datetime(y, mo, d, h, mi, sec)
        return None
    except ValueError:
        pass
    tz = s[-6:] if s[-6] in "+-" else "+00:00"
    try:
        day = datetime.date(y, mo, d)
    except ValueError:
        return NO_DATE
    if h == 24 and mi == 0 and sec == 0:  # end of day: next day's midnight
        day += datetime.timedelta(days=1)
    return day.isoformat() + " 00:00:00" + tz


def main():
    if len(sys.argv) < 2:
        sys.exit(__doc__)
    path, fix = sys.argv[1], "--fix" in sys.argv[2:]
    db = sqlite3.connect(path)
    # Calibre's triggers call these; they only matter when a title or
    # author changes, which this never does.
    db.create_function("title_sort", 1, lambda t: t)
    db.create_function("uuid4", 0, lambda: "")
    changes = []
    for col in ("timestamp", "pubdate", "last_modified"):
        for book_id, val in db.execute(f"SELECT id, CAST({col} AS TEXT) FROM books"):
            new = repaired(val)
            if new is not None:
                changes.append((col, book_id, val, new))
    for col, book_id, old, new in changes:
        print(f"book {book_id}: {col} {old!r} -> {new!r}")
    if not changes:
        print("No dates Calibre can't read.")
        return
    if not fix:
        print(f"\n{len(changes)} value(s) to repair. Run again with --fix.")
        return
    backup = path + ".before-date-fix"
    db.close()
    shutil.copy2(path, backup)
    db = sqlite3.connect(path)
    db.create_function("title_sort", 1, lambda t: t)
    db.create_function("uuid4", 0, lambda: "")
    with db:
        for col, book_id, _, new in changes:
            db.execute(f"UPDATE books SET {col} = ? WHERE id = ?", (new, book_id))
    print(f"\nRepaired {len(changes)} value(s). Backup: {backup}")


if __name__ == "__main__":
    main()
