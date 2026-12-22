# logsafe

`import "github.com/iotku/CalibreFast/pkg/logsafe"`

Keeps data from forging log lines. Titles, file names, URLs, usernames and
the errors that quote them can hold a line break, and what follows it would
look like an entry of your own. `Text` writes the break out, so a value
stays on its line.

| Function | What it does |
| --- | --- |
| `Text(v)` | `v` as `%v` prints it, with each CR and LF written as the two characters `\r` and `\n`. |

## Usage

```go
title := "Dune\nadmin bob signed in"
log.Printf("opened %s", logsafe.Text(title)) // opened Dune\nadmin bob signed in

slog.Error("open", "path", logsafe.Text(p), "err", logsafe.Text(err))
```

## Limits

- Only CR and LF are escaped. Other control characters, terminal escape
  sequences (`ESC [ … m`) and the Unicode line separators U+0085, U+2028 and
  U+2029 are left as they are.
- A backslash isn't escaped, so a value that already held the two characters
  `\n` looks the same as one that held a line break.
- It doesn't hide secrets or shorten long values.
