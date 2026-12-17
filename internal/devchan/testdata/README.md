# devchan fixtures

`claude-2.1.345-dev-channels.raw` is a raw capture of a claude 2.1.345
development-channels prompt, 80 columns, with its escape and color sequences,
sha256 `11a0556545db63bff0a4eaaf5f3193bbfe885ba2854e324cfc756889e96a7358`.

`claude-2.1.345-dev-channels.txt` is the same capture with the color sequences
removed. It is the form the daemon reads: the watchdog captures with
`capture-pane -p -J`, which prints no escape, and `panestate.Normalize` refuses
any ESC byte. The pattern, the sample beside it and every devchan test use this
form; the raw form is kept as the record of what the screen looks like, and a
test pins that the stripped file is the raw one with its color sequences
removed.
