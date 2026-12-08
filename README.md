# XDCC TUI Advanced

A fork of [ostafen/xdcc-cli](https://github.com/ostafen/xdcc-cli): search files on XDCC indexes and download them from IRC bots, now with an interactive terminal interface. It is based on the [goirc](https://github.com/fluffle/goirc) library and [Charm](https://charm.sh) (Bubble Tea, Lip Gloss).

## What's new in this fork
- **TUI** (`xdcc` or `xdcc ui`): search, live filter, sources per file, downloads with progress bars, all in one screen.
- **Downloads**: resume from `.part` files, even from a different bot; switch source, interrupt or delete a download; a history of completed downloads (time, average speed, source).
- **Servers tab**: persistent connections to every known network, shared by downloads (no waiting for connect or "stay connected N seconds" rules). Connect, disconnect, edit host/port/TLS/nick/password, and read the system messages of all servers.
- **Registered nicks**: SASL login, with a NickServ IDENTIFY fallback.
- **Search**: xdcc.eu and xdcc.rocks, results grouped by file with numbered IDs, coloured tables.
- **Download directory** saved as default, with a free space check.

## Installation

With Go 1.24 or later:

```bash
git clone https://github.com/antonio2486/xdcc-tui-advanced.git
cd xdcc-tui-advanced
make # this will output a bin/xdcc executable
```

## Usage

```bash
foo@bar:~$ xdcc
```

![Search](screenshots/search.png)
![Downloads](screenshots/downloads.png)

1. **Search**: type some keywords and press `enter`. Results are grouped by file; the green ones have more sources. Press `/` to filter them.
2. **Download**: `d` downloads the selected file from its first bot, `enter` lets you pick another bot. `o` changes the download directory.
3. **Downloads tab** (`tab`): progress, speed and ETA. `x` interrupts, `s` switches bot and resumes, `r` retries, `delete` removes a partial file, `h` shows the history.
4. **Servers tab** (`tab` again): connection state of every network and their messages. `c`/`x` connect/disconnect, `e` edits nick, password, port and TLS.

`shift+tab` goes back, `?` shows all keys, `q` quits.

Server connections are managed on their own, separately from downloads: the TUI connects to the known networks in the background, reconnects when they drop, and a download simply uses the connection that is already open.

See [USER-GUIDE.md](USER-GUIDE.md) for all keys, commands and files.

## Notes

This software comes with no warranty. Use it at your own risk.
The developers are not responsible for any illicit use of it.
