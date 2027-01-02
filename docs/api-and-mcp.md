# API keys and AI assistants (MCP)

An API key lets an AI assistant — Claude, ChatGPT or any other
[MCP](https://modelcontextprotocol.io) client — or your own script use the
server on your behalf: find a film, say what is on TV, mark an episode
watched, start a download.

## Create a key

**Settings → My Settings → Apps & Devices → API Keys & AI → Create Key.** Give it a
name and choose what it may do:

- **Read Only** — search the library, see details, the episode calendar and
  what is on TV. Changes nothing.
- **Read & Act** — also mark titles watched and start downloads (when the
  server has a download addon).
- **Administration** (admins only) — also scan the library, restart addons
  and list the profiles.

The key is shown once; copy it then. The page lists your keys with when
each was last used, revokes a key at once, and shows the last changes made
with keys. A key never has more rights than its profile, and no key can
create keys, change passwords, sign devices in or get IPTV links. A new
password (or removing it) ends all of the profile's keys, as it ends its
sign-ins: create new ones afterwards. Kid profiles have no keys. A profile
without a password can use its keys only from the home network.

## Connect an assistant

The MCP server is at `/mcp` on your server's address (the page uses the
[public address](public-address.html), when it is set). The page shows these
lines with your address and key filled in.

Claude Code:

```sh
claude mcp add --transport http antresol https://media.example.org/mcp \
  --header "Authorization: Bearer YOUR_KEY"
```

Claude Desktop (`claude_desktop_config.json`, needs Node.js):

```json
{ "mcpServers": { "antresol": { "command": "npx",
  "args": ["-y", "mcp-remote", "https://media.example.org/mcp",
           "--header", "Authorization: Bearer YOUR_KEY"] } } }
```

Any other client: the Streamable HTTP transport at
`https://media.example.org/mcp` with the header
`Authorization: Bearer YOUR_KEY`.

Tools: `search_library`, `get_item`, `continue_watching`, `recently_added`,
`tv_now`, `upcoming_episodes`, `server_status`, `discover_titles`;
with Read & Act also `set_watched`, `download_title`; with Administration
also `scan_library`, `restart_addon`, `list_profiles`. No tool deletes
anything. `server_status` says how full the media disk is only to an
administrator’s key.

## The API

The same key works with the server's HTTP API: send
`Authorization: Bearer YOUR_KEY` to the `/api/…` routes the web app uses.
A Read Only key gets `GET` requests only. An Administration key reads
whatever its admin reads, except what no key can get (above), but writes with
admin rights only to scan the library, enable or disable an addon and call an
addon's `acquire` (what the tools above do): changing the settings,
installing, updating or removing an addon, and the file manager need the
signed-in web app, so a leaked key cannot install code or redirect mail. A
key may make about 120 requests a minute (`429` with `Retry-After` beyond
that). A batch sent to `/mcp` counts as one request and may hold up to 20
messages.

A request with a key and no cookie is accepted from any origin, a browser
extension's background requests (which carry their own `Origin`) included;
the body of a request that changes something must still be JSON. The
server answers no CORS, so another site's page cannot send such a request.

### Offline copies with several audio tracks

The apps download a video for offline play as an MP4 copy the server makes:
`POST /api/device-copies` with `{"fileId", "quality"}` (`auto`, `original`,
`1080`, `720`, `480`). To carry several voice-overs, send them in order in
`audio`: the file's own track as `{"index": 2}`, a track from an audio file
beside the video as `{"src": "…"}` (the `src` the player's track list gives).
The first one plays by default; the others can be switched to offline. Each
track keeps its codec when Apple's player plays it, otherwise it becomes AAC
stereo, and each is tagged with its language and its voice-over's name.
Without `audio`, the older `audioIndex`/`audioSrc` (one track) or nothing
(the server's own choice) work as before.

`GET /api/device-copies/options?fileId=…&quality=…` lists what such a copy
can carry, with sizes to show before the download:

```json
{"fileId": 7, "durationMs": 7200000,
 "quality": {"selected": "auto", "applied": "1080", "remote": true},
 "video": {"copy": false, "height": 1080, "bytes": 7200000000},
 "audio": [
  {"index": 1, "codec": "ac3", "channels": 6, "lang": "eng", "title": "Original",
   "copy": true, "bytes": 576000000, "preferred": false, "original": true},
  {"index": 2000, "src": "a6ebe379", "external": true, "codec": "ac3", "channels": 6,
   "lang": "rus", "title": "Студия", "copy": true, "bytes": 403200000,
   "preferred": true, "original": false}]}
```

`lang` (ISO 639-2) and `title` are what the copy's track is tagged with;
`copy: false` means it is re-encoded to AAC; `preferred` is the track a copy
without `audio` carries; `original` is the title's original language. The
sizes are estimates.

`GET /api/files/{id}/segments` gives a film's or an episode's recap, intro
and credits without starting a play, in the same shape as the `segments` of
`POST /api/play`: `{"fileId": 7, "segments": [{"kind": "intro", "startSec":
62.5, "endSec": 151}]}` (an empty list while none are known; they can appear
later, after the server has looked at the file). The apps keep them with an
offline copy for the skip buttons. A file the profile may not see is 404; a
profile out of screen time gets the same 403 as a play.

### Cast and episodes

`GET /api/items/{id}` and `GET /api/title/{kind}/{tmdbId}` list the `cast`
(`name`, `character`, `photo`, and the person's TMDB `id` when known).
`GET /api/people/{id}` answers `{"url": "https://www.imdb.com/name/nm…/"}`,
or the person's TMDB page when there is no IMDb id; with `?go=1` it redirects
there. A kid's profile gets 403.

Each episode of `GET /api/tracking/{kind}/{tmdbId}/episodes` may carry
`still` (a picture), `overview` and `durationSec`: the library's for an
episode the server has, else TMDB's. Unknown ones are left out.

### The place in a book

A reader saves a book's or a comic volume's place with
`PUT /api/progress/{itemId}` (`{"locator", "fraction"}`: an EPUB CFI or
`page:N`, and the read share 0..1) and gets 204. A reader that stays open may
add `ifUpdatedAt`, the `updatedAt` it last saw (from `GET /api/progress/{itemId}`
or the `progress` of `GET /api/books/{id}`; `""` when there was none), so as not
to write over a place saved meanwhile on another device:

- the stored place is still of that time: saved, the answer is 200 with the
  place as `GET /api/progress/{itemId}` gives it (the new `updatedAt` is the
  next `ifUpdatedAt`);
- it is not: nothing is saved, the answer is 409 with the current place, in the
  same shape.

Video and audiobook positions take no condition (`ifUpdatedAt` is ignored).

### Watch time played offline

A player saves its place with `PUT /api/progress/{itemId}`
(`{"positionMs", "durationMs", "updatedAt"}`, `updatedAt` being when it was
recorded: a report sent later from an offline queue is placed at that time).
The statistics' watch time is then inferred from the positions. A player
that measures the time it played itself (player time advancing while
playing, seeks and pauses left out) also sends it in `played`, per sitting:

```json
{"positionMs": 5400000, "durationMs": 6000000, "updatedAt": "2026-03-02T00:45:00Z",
 "played": [{"id": "3f2c…", "from": "2026-03-01T23:15:00Z",
             "to": "2026-03-02T00:45:00Z", "ms": 5400000}]}
```

`id` is the client's name for a sitting (up to 64 characters), `from` and
`to` its start and the moment of the report in server time, `ms` what it has
played so far. A sitting only grows: send the same `id` with its new `ms` in
later reports. The server counts each `id` once, only what is new in it (a
report sent again adds nothing) and spreads it over the UTC days between
`from` and `to`, so 90 minutes watched offline across midnight count on both
days. A report with `played`, an empty list too, is not inferred from; the
time counts even when its position is older than another device's. A sitting
counts at most its length at the fastest speed (2× for video, 3× for
audiobooks, in book time) and twice the item's duration, and only within 31
days; sittings of one report that overlap in time count that time once.
Entries that cannot be read are left out; at most 200 per report.
