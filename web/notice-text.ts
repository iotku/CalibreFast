/**
 * How a notification reads: the notifications menu (nav.ts) and system
 * notifications (sw.ts) word it alike, as templates/notifications.html does.
 */

export interface Notice {
    id: number;
    /** placeholder_added, favorite_author, favorite_series, favorite_tag, hardcover_relink, shelf_invite, shelf_promoted, shelf_helper_added, user_placeholder_filled, user_placeholder_listed, backup_failed, suggestion_reviewed, report_reviewed, request_filled, request_listed or request_declined (notifications.go, contributions.go). */
    kind: string;
    title: string;
    on_deck: boolean;
    seen: boolean;
    href: string;
    /** favorite_*: the author or series, and how many of its books are new. */
    subject?: string;
    count: number;
    /** placeholder_added: the saved book's authors ("A & B"), if known. */
    authors?: string;
    /** The book it's about (one of them, if several): the saved book now in the library, or a new one. */
    book_uuid?: string;
}
/** A notice's headline and the line under it (may be empty). */
export function noticeText(n: Notice): [headline: string, note: string] {
    const many = n.count > 1;
    const subject = n.subject ?? "";
    switch (n.kind) {
        case "favorite_author":
            return many ? [`${n.count} new books by ${subject}`, "An author you follow"] : [n.title, `New, by ${subject}`];
        case "shelf_invite": // title: who invites; subject: the shelf
            return [`${n.title} invites you to help with a shelf`, subject];
        case "shelf_promoted": // title: who made it global; subject: the shelf
            return [`${subject} is a global shelf now`, "You still edit it: please keep it tidy for everyone"];
        case "shelf_helper_added": // title: the admin; subject: the shelf
            return [`${n.title} added you to the global shelf ${subject}`, "You can edit its books: please keep it tidy for everyone"];
        case "user_placeholder_filled": // title, authors: the library book a book the user brought is now
            return ["Your book is in the library:", `${n.title}${n.authors ? ` by ${n.authors}` : ""}`];
        case "user_placeholder_listed": // title, authors: the global placeholder it is now; not in the library yet
            return ["Your book is listed as missing from the library:", `${n.title}${n.authors ? ` by ${n.authors}` : ""}`];
        case "suggestion_reviewed": // title, authors: the book; subject: accepted, partly accepted or declined
            return [`Your suggestion was ${subject}:`, `${n.title}${n.authors ? ` by ${n.authors}` : ""}`];
        case "report_reviewed": // title, authors: the book; subject: resolved or dismissed
            return [`Your report was ${subject}:`, `${n.title}${n.authors ? ` by ${n.authors}` : ""}`];
        case "request_filled": // title, authors: the library book asked for
            return ["The book you asked for is in the library:", `${n.title}${n.authors ? ` by ${n.authors}` : ""}`];
        case "request_listed": // title, authors: the placeholder listing it as coming
            return ["The book you asked for is listed as coming:", `${n.title}${n.authors ? ` by ${n.authors}` : ""}`];
        case "request_declined": // title, authors: the book asked for; subject: the staff's reply
            return [`Your request for ${n.title} was declined`, subject];
        case "backup_failed": // title: the backup; subject: the error (admins only)
            return [`A backup failed its check: ${n.title}`, subject];
        case "hardcover_relink":
            return ["Link Hardcover again", `To ${n.title}`];
        case "favorite_series":
            return many ? [`${n.count} new books in ${subject}`, "A series you follow"] : [n.title, `New in ${subject}`];
        case "favorite_tag":
            return many ? [`${n.count} new books tagged ${subject}`, "A tag you follow"] : [n.title, `New, tagged ${subject}`];
        case "placeholder_added":
            // As notifications.html words it: the book, smaller, under the headline.
            return ["Saved book added:", `${n.title}${n.authors ? ` by ${n.authors}` : ""}${n.on_deck ? " · On deck" : ""}`];
        default:
            // A kind this build doesn't know: a service worker a version behind
            // the server wakes for its pushes until the new one takes over.
            // Say nothing it might get wrong (TestNoticeTextKinds keeps this
            // for that case only).
            return ["New notification", n.title];
    }
}

/** The book whose cover a notice shows: one book's (a saved book that arrived, one new book); "" for none. */
export function noticeCover(n: Notice): string {
    return n.book_uuid && n.count <= 1 ? n.book_uuid : "";
}
