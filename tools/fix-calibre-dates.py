#!/usr/bin/env python3
"""Repair dates in a Calibre metadata.db that Calibre itself can't open.

Calibre's fast date parser (calibre/db/tables.py c_parse) fails the whole
library on a books.timestamp, pubdate or last_modified it can split into
fields but that isn't a real date: "ValueError: hour must be in 0..23, not 24".
Older CalibreFast versions could store such a value as the book file gave it
(ISO 8601's end-of-day "2009-11-24T24:00:00Z").

With --standardize it also rewrites every books.pubdate Calibre can read but
that isn't in the form Calibre writes ("2012-07-18 06:00:00+00:00": UTC, a
space before the time): date-only "2012-07-18", "2012-07-18T00:00:00Z",
offsets, PDF dates. The moment stays the same; a date with no time is
midnight UTC, as Calibre reads it, and a year or month alone is its first
day. The text "None" or "null" (a missing value some tool wrote out) becomes
Calibre's no date. Other text that isn't a date is listed and left alone
(Calibre shows no date for it).

Usage (close Calibre and stop CalibreFast first; a backup is made):
    python3 -I tools/fix-calibre-dates.py "/path/to/Library/metadata.db"         # report only
    python3 -I tools/fix-calibre-dates.py "/path/to/Library/metadata.db" --fix   # repair
    add --standardize to either to include pubdates in other formats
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
    try:
        day = datetime.date(y, mo, d)
    except ValueError:
        return NO_DATE
    if h == 24 and mi == 0 and sec == 0:  # end of day: next day's midnight
        day += datetime.timedelta(days=1)
    # The time can't be trusted, so the day is kept at midnight UTC: what
    # CalibreFast's normalizeDate stores for the same text.
    return day.isoformat() + " 00:00:00+00:00"


CALIBRE_FORM = re.compile(r"^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(\.\d{1,6})?\+00:00$")
PARTIAL = re.compile(r"^(\d{4})(?:-(\d{2})(?:-(\d{2}))?)?$")
PDF = re.compile(r"^[Dd]:(\d{4})(\d{2})?(\d{2})?(\d{2})?(\d{2})?(\d{2})?(Z|[+-]\d{2}'?\d{2}'?)?$")
UTC = datetime.timezone.utc


def calibre_form(t):
    """t (naive is UTC, as Calibre assumes) as Calibre writes a pubdate."""
    if t.tzinfo is None:
        t = t.replace(tzinfo=UTC)
    t = t.astimezone(UTC)
    return f"{t.year:04d}-{t.month:02d}-{t.day:02d} {t.hour:02d}:{t.minute:02d}:{t.second:02d}+00:00"


def parse_date(s):
    """A datetime for the date text s, or None when it isn't one."""
    m = PARTIAL.match(s)
    if m:
        y, mo, d = m.groups()
        try:
            return datetime.datetime(int(y), int(mo or 1), int(d or 1))
        except ValueError:
            return None
    m = PDF.match(s)
    if m:
        y, mo, d, h, mi, sec, tz = m.groups()
        try:
            t = datetime.datetime(int(y), int(mo or 1), int(d or 1), int(h or 0), int(mi or 0), int(sec or 0))
        except ValueError:
            return None
        if tz and tz != "Z":
            tz = tz.replace("'", "")
            off = datetime.timedelta(hours=int(tz[1:3]), minutes=int(tz[3:5]))
            t = t.replace(tzinfo=datetime.timezone(off if tz[0] == "+" else -off))
        return t
    iso = s
    if len(iso) > 10 and iso[10] in "Tt":
        iso = iso[:10] + " " + iso[11:]
    if iso.endswith(("Z", "z")):
        iso = iso[:-1] + "+00:00"
    try:
        return datetime.datetime.fromisoformat(iso)
    except ValueError:
        return None


def standardized(val):
    """None if val is a pubdate in Calibre's own form (or empty), else
    (new value or None when it isn't a date)."""
    if val is None:
        return None
    s = val.strip()
    if s == "":
        return None
    if s.lower() in ("none", "null"):  # a missing value written out as text
        return (NO_DATE,)
    if CALIBRE_FORM.match(s):
        try:
            datetime.datetime.strptime(s[:19], "%Y-%m-%d %H:%M:%S")
            return None
        except ValueError:
            pass
    t = parse_date(s)
    return (calibre_form(t) if t else None,)


def main():
    args = sys.argv[1:]
    paths = [a for a in args if not a.startswith("--")]
    if len(paths) != 1 or any(a not in ("--fix", "--standardize") for a in args if a.startswith("--")):
        sys.exit(__doc__)
    path, fix, standardize = paths[0], "--fix" in args, "--standardize" in args
    db = sqlite3.connect(path)
    # Calibre's triggers call these; they only matter when a title or
    # author changes, which this never does.
    db.create_function("title_sort", 1, lambda t: t)
    db.create_function("uuid4", 0, lambda: "")
    changes, unreadable = [], []
    for col in ("timestamp", "pubdate", "last_modified"):
        for book_id, val in db.execute(f"SELECT id, CAST({col} AS TEXT) FROM books"):
            new = repaired(val)
            if new is None and standardize and col == "pubdate":
                std = standardized(val)
                if std is not None:
                    if std[0] is None:
                        unreadable.append((book_id, val))
                        continue
                    new = std[0]
            if new is not None:
                changes.append((col, book_id, val, new))
    for col, book_id, old, new in changes:
        print(f"book {book_id}: {col} {old!r} -> {new!r}")
    for book_id, old in unreadable:
        print(f"book {book_id}: pubdate {old!r} isn't a date: left alone")
    if not changes:
        print("Nothing to change." if standardize else "No dates Calibre can't read.")
        return
    if not fix:
        again = "--fix --standardize" if standardize else "--fix"
        print(f"\n{len(changes)} value(s) to change. Run again with {again}.")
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
    print(f"\nChanged {len(changes)} value(s). Backup: {backup}")


if __name__ == "__main__":
    main()
