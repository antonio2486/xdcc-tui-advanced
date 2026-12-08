# xdcc-cli — Quick guide

## Build

```bash
make            # creates bin/xdcc
```

Optional: `ln -s "$PWD/bin/xdcc" ~/.local/bin/xdcc` to run it as `xdcc` from
anywhere.

## Interactive interface (TUI)

```bash
xdcc                          # in a terminal: opens the interface
xdcc ui -o ~/Downloads        # same, with options (-o, --ssl-only, --wait, --log, --results)
```

It shows the last search at startup. Colours: **green** = 3+ bots, **yellow**
= 2 bots or bots disagreeing on size, **grey** = 1 bot.

| Where | Key | Action |
|---|---|---|
| search field | `enter` | search (also saves the results for the CLI IDs) |
| search field | `esc` | go to the results |
| results | `↑/↓` `j/k` | move |
| results | `enter` | list the bots of the file |
| results | `d` | download from bot 1 |
| results | `/` | live filter (`enter` keeps it, `esc` clears it); not saved |
| results | `ctrl+f` | new search |
| bots | `enter` / `d` | download from the selected bot |
| downloads | `x` | interrupt (the `.part` is kept) |
| downloads | `s` | switch bot: stops, lets you pick another, resumes |
| downloads | `r` | retry the same bot |
| anywhere | `tab` / `shift+tab` | search → downloads → servers, or backwards |
| downloads | `delete` | delete an interrupted/failed download and its partial file from disk (asks first) |
| search / downloads | `h` | history of completed downloads (date, time taken, average speed, source); `esc` back |
| search / downloads | `o` | change the download directory (`tab` completes the path; saved as default) |
| servers | `c` / `r` | connect / reconnect the selected server |
| servers | `x` | disconnect (asks first if downloads use it; their `.part` is kept) |
| servers | `e` / `n` | edit the server / add a new one (host, port, TLS, nick, password, autoconnect) |
| servers | `a` | autoconnect on/off |
| servers | `delete` | remove the server from the list (asks first) |
| servers | `enter` / `esc` | show only that server's messages / all messages |
| anywhere | `q` / `ctrl+c` | quit (asks first if downloads are active; partial data is kept) |
| anywhere | `?` | full help |

Inside the TUI the log appears in the bottom panel and is still written to
the log file. Outside a terminal (scripts, cron) use the commands below:
their output and exit codes do not change, and colours are dropped
automatically when piped or with `NO_COLOR=1`.

## Commands

### `xdcc search <keywords...>`

Searches **xdcc.eu** and **xdcc.rocks** and prints **one row per file**, with
the number of bots (sources) that offer it. Each file gets a short **ID**
(01, 02, ...).

Keywords can be in **any order** and can be parts of words (`yes` matches
`YesLogic`). Only the longest keyword is sent to the search engines; the
results are then filtered locally for all keywords.

A size like `~628MB*` means the sources report different sizes. Check them
with `xdcc sources <ID>`.

### `xdcc filter <keywords...>` / `xdcc filter --reset`

Narrows down the **last search** locally, with no new query. Filters add up
and the IDs are renumbered. `--reset` shows every result again.

### `xdcc sources <ID>`

Lists the bots offering that exact file, numbered `1, 2, 3...`, with network,
channel, bot, pack, size and search engine.

### `xdcc get <ID[:source]|url> [...]`

| Argument | Example | Meaning |
|---|---|---|
| ID | `3` or `03` | file 3 of the last search, from source 1 |
| ID:source | `03:2` | file 3 from source 2 (see `xdcc sources 03`) |
| range / list | `1-4`, `1,5,9` | several files, each from its source 1 |
| URL | `'irc://irc.example.net/#chan/Bot/123'` | an explicit pack (quote it!) |

| Flag | Default | Meaning |
|---|---|---|
| `-o <dir>` | saved default or `~/Downloads` | output directory (must exist) |
| `--for <time>` | | trial: stop cleanly after `<time>` (`30s`, `2m`), keeping the data |
| `--restart` | off | throw away a partial download and start from zero |
| `--wait <time>` | `15m` | how long to wait for the bot to start sending |
| `--ssl-only` | off | never fall back to unverified SSL or plain text |
| `-i <file>` | | file with one ID or URL per line (`;` starts a comment) |

### Common flags

| Flag | Default | Meaning |
|---|---|---|
| `--log <file>` | `~/.local/state/xdcc-cli/xdcc.log` | log file; `--log ""` disables it (`search` and `get` only) |
| `--results <file>` | `~/.cache/xdcc-cli/last-search.json` | saved search results used by IDs |

## Example: find the fastest bot by hand

```bash
$ xdcc search debian netinst
| ID | File Name                       | Size  | Sources |
| 01 | debian-12.5.0-amd64-netinst.iso | 628MB |    3    |

$ xdcc sources 01                       # which bots offer it?
| # | Network         | Channel | Bot       | Pack | Size  | Engine     |
| 1 | irc.example.net | #linux  | IsoBot|01 |  4   | 628MB | xdcc.eu    |
| 2 | irc.example.net | #linux  | IsoBot|02 |  4   | 628MB | xdcc.eu    |
| 3 | irc.other.org   | #isos   | Mirror    | 112  | 628MB | xdcc.rocks |

$ xdcc get 01:1 -o ~/Downloads --for 30s   # try source 1 for 30 seconds
... session: 3.6 MB in 30s, avg 122 KB/s ...   (too slow)

$ xdcc get 01:3 -o ~/Downloads             # continue from source 3
... resuming at 3.6 MB of 628.0 MB (0.6%): sending DCC RESUME
... | now 4.1 MB/s | avg 3.9 MB/s | ETA 2m31s
```

You can also stop any download with **Ctrl+C** (twice within 3 s to force
exit) and continue it later, from the same bot or from another one: nothing
already downloaded is lost.

## How partial downloads work

While downloading, the output directory contains:

| File | Meaning |
|---|---|
| `name.part` | the data received so far |
| `name.part.json` | metadata: expected size and the history of sources tried |
| `name.part.lock` | prevents two downloads of the same file at once |

When the download completes, `name.part` is renamed to `name` and the other
two files are removed.

The tool **refuses** to resume, and leaves the `.part` untouched, when:
- the bot announces a **different size**: it is probably a different file;
- the bot sends a **different file name** than the one you chose: the search
  index is probably outdated;
- the bot **does not support resume** (no answer within 30 s).

Then pick another source, or use `--restart` to start from zero.

If the final file already exists with the right size, `get` just says
"already downloaded". It never overwrites a different existing file.

## Completed downloads and history

Completed downloads leave the downloads list and go to the history (`h`):
completion date and time, file, size, time spent receiving (over all
resumes), average speed, network and bot. It is saved in
`~/.local/state/xdcc-cli/history.json`.

## Download directory

Files go to the saved default directory, or to `~/Downloads` (or
`$XDG_DOWNLOAD_DIR`) if none is saved; it is created if missing. The default is
in `~/.config/xdcc-cli/config.json`:

```json
{"download_dir": "/data/xdcc"}
```

- TUI: the directory and its free space are shown at the top; `o` changes it
  (asks before creating a missing one). Running downloads stay where they are.
- CLI: `-o dir` overrides it for one command (the directory must exist).
- Before a download starts, the TUI warns if the free space is less than what
  is left to download, and asks for confirmation.
- The partial `.part` file is written in the same directory and renamed at the
  end: no temporary directory, no copy.

## Servers and persistent connections (TUI)

The TUI keeps **one connection per IRC network**, opened in advance, so a
download does not wait for connecting, identifying, or rules like "you must
be connected for 120 seconds". Downloads on the same network share that
connection.

- Known servers live in `~/.config/xdcc-cli/servers.json` (chmod 600). Every
  search adds the networks it finds, and counts how often each one appears.
  The most used servers are listed first.
- At startup, and after each search, the TUI connects to every server with
  autoconnect on: one new connection every 2 s, at most 4 at a time. Dropped
  connections are retried after 30 s, 2 min, then 10 min. A wrong NickServ
  password or a ban is not retried.
- The **servers** tab shows each server's state, nick, identification,
  uptime and downloads, plus the system messages of all servers (notices,
  MOTD, NickServ, errors).
- With nick and password set, the TUI logs in with **SASL** while connecting
  (before it is visible on the network; some networks only lift connection
  throttling for SASL users). If the server does not support SASL, or the
  login fails, it falls back to `/msg NickServ IDENTIFY`.
- TLS `auto` on ports 6660-6669 tries plain text first, then SSL; on other
  ports SSL first. If a network asks for SSL on 6697, set port 6697 and TLS
  `on` (`e` in the servers tab).
- IRC colour and bold codes are removed from the server messages.
- `xdcc get` (CLI) still opens its own connection per command, using the
  nick and password from `servers.json`.

## Registered nicks (NickServ)

Some channels only accept nicks registered with NickServ (error "the channel
requires a nick registered with NickServ"). Register the nick once yourself,
for example with irssi. Then set nick and password for that server: in the
TUI servers tab (`e`), or in `~/.config/xdcc-cli/servers.json`:

```json
{"version": 1, "servers": [
  {"host": "irc.example.net", "port": 6697, "tls": "auto",
   "nick": "mynick", "password": "mypassword", "autoconnect": true}
]}
```

```bash
chmod 600 ~/.config/xdcc-cli/servers.json   # required: the tool refuses a readable file
```

An old `accounts.json` is imported automatically the first time.

On those networks `get` and the TUI connect with that nick, identify with
NickServ, wait for the confirmation and only then join the channel. A wrong
password stops the download with a clear error. The password never appears
in the log. Use `--servers <file>` for another file.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | all downloads completed (or were already complete) |
| 1 | at least one download failed |
| 130 | interrupted by Ctrl+C or stopped by `--for`; partial data kept. Scripts must not treat it as success. |

## Good to know

- **Parallel downloads**: run several `xdcc get` commands in different
  terminals, each for a **different** file. Each one opens its own IRC
  connection, and some networks ban users with too many connections from the
  same IP: keep it to **at most 2 downloads per network**.
- **Search engine limits**: xdcc.eu returns at most 1000 results (no
  pagination), xdcc.rocks is read for up to 20 pages. When a limit is hit you
  get a warning: use a more specific keyword.
- **IDs refer to the last search** (or filter) that returned results. `get`
  prints which search it uses and warns when it is more than a day old.
- **Search results come from external indexes** and may be outdated. If the
  bot is offline or the pack has changed, the log says so.
- **Registered nicks are not supported yet**: such channels fail with "the
  channel requires a nick registered with NickServ".
- **Read the log**: `less ~/.local/state/xdcc-cli/xdcc.log`.
