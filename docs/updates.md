# Health and updates

**Settings → Server → Health** is one list about whether everything works. Each check is a row:
a ring (a green check, an orange or red "!", a grey dash for something you did not set up) and a
short value. A row that needs something opens with a tap: the sheet says what is wrong and gives
one action or one command to copy. The groups:

- **Access**: how the server sees your connection (at home or not, and why: a proxy it was not
  told about, a name it does not know), the public address, and whether HTTPS reaches the server;
- **Disk and Folders**: whether the server can write to the media folders (if not, a ready
  command), how much room is left on the media disk and on the settings disk, how the last scan
  ended;
- **Video**: whether ffmpeg is there, the graphics card, intro detection;
- **Catalog and Internet**: the TMDB key, whether the server reaches GitHub and the sites with
  descriptions, the clock and time zone;
- **TV and Mail**: whether the TV sources refresh, whether mail is set up;
- **Versions and Updates**: the server's version and each extension's, and what is newer;
- **Addon Services**: whether the extensions' [helper services](addon-services.html) answer (the
  group is there when extensions declare such services).

What you did not set up (mail, a public address, a graphics card) is grey and never counts as a
fault. The TMDB key and the mailbox's sign-in are tested only by the button in their sheet (no
letter is sent). **Check Again** asks everything again.

![Health](images/guide/en/health.png)

## Update the server

In the folder with `compose.yml`:

```sh
docker compose pull
docker compose up -d
```

When a new version comes out, the row of the server says so, and its sheet has this command with a
**Copy** button: the server cannot replace its own container. Settings and the
database live in the `antresol-config` volume and are kept. Before updating, read what is new:
[Releases](releases.html). If a version needs anything from you, it says so there.

An administrator also sees a **Version … Is Out** banner in the corner of the web app (checked at
most every six hours); **Hide** hides that release on this device, and the next one shows again.
Apps and scripts can read the same answer at `GET /api/updates` (an administrator's session or an
[API key](api-and-mcp.html) with Administration): `version`, `latest`, `releaseUrl`, `checked`
(whether GitHub answered), `newer` and `docker`.

## Update an extension

Under **Versions and Updates**, tap the row of an extension with a newer version and press
**Update**. No server restart.

## Automatic updates

**Extensions.** Turn on **Settings → Server → Extensions → Update Extensions Automatically**. The
server looks for new versions about every six hours and installs them while nobody is watching or
listening. An extension that needs a newer server waits until the server is updated.

**The server and the helper services.** These are containers, so something outside them has to
update them on a schedule: a container updater of your choice, or one line of `crontab -e` on the
machine with `compose.yml`:

```sh
0 5 * * * cd /path/to/antresol && docker compose pull -q && docker compose up -d
```

Only a container whose image has changed is started again. Playback stops at that moment, so pick
an hour when nobody watches, and keep a copy of the settings (see [Go back](#go-back)).

What gets updated depends on the tag after the image's name in `compose.yml`:

- `latest` brings every new version by itself. For a [helper service](addon-services.html) that may
  be a version its extension has not been checked with yet.
- An exact number, such as `1.2.3`, stays until you change it. The number in an extension's block is
  the one it was checked with; after an update of the extension, look whether its README names a
  newer one.

## What the server does in the background

**Settings → Library → Library Processing** shows the progress of the background work: the library
scan, cleaned voice-overs, scrubbing previews, intro and credits detection, music loudness,
audiobook transcripts, library compression, voice-over alignment. For each task you see how much
is done, whether it runs now or what it is waiting for, and when it last ran; a task waiting its
turn has a round ▶ button to run it now. The compression row opens the compression's own page: the
savings, the queue, the suggestions, what is not suggested and why, and the history. The page
refreshes by itself.

![Library Processing](images/guide/en/tasks.png)

All of these but the scan are heavy tasks: they read or re-encode whole files. They share one
queue and run at the lowest priority, one job at a time, new files before the old library and the
newest first. They wait while someone is watching, and for a few seconds while the web app loads a
page.

- What is needed right now does not wait: previews and cleaned or aligned voice-overs of what is
  playing, and of the next episode, are made at once, on a single processor thread while someone is
  watching.
- New files (added less than 48 hours ago) and what a person has just asked for are processed at
  any time nobody is watching. A new file does not wait behind an old one: the old one pauses and
  goes on afterwards.
- Everything else is the old library; a request for the whole library counts as old work too.

**Settings → Server → Heavy Tasks** says when the old library is processed: **When Nobody Is
Watching** (the default) or **Only at Set Hours**, on the days and at the times you choose, in the
server's time zone. When the hours end, nothing more of the old library starts: a compression under
way is interrupted and starts again in the next window, the other tasks finish what they are on.

A task that is waiting has **Run Now**: it goes ahead of the queue and of the hours until it has
finished its current round or you press **Back to Schedule**. The other tasks wait for it, and
while nobody is watching it uses the whole processor. Press it on several tasks and they go one at a
time, in the order you pressed: the next one starts when the one before finishes its round or goes
back to the schedule, or while that one has nothing to work on for a moment. What is needed right
now still starts at once, and a task you started this way pauses for it. Compression still pauses
while someone is watching, and the tasks pressed after it wait too. A restart of the server forgets
**Run Now**.

What each task does is set up where it belongs: in **Library**, **Processing** and **AI
Assistant**.

### How compression judges the picture

Before it compresses a video, the server encodes a few short stretches of it (the heaviest, the
darkest and an ordinary one) at several settings and compares them with the source. The quality
you pick says how alike they must be. The usual limits, on average over the checked stretches and
for any single one:

| Quality | Usual average | Usual single stretch | Lowest average for a grainy source |
| --- | --- | --- | --- |
| **High** | 98.5% | 98% | 97.5% |
| **Balanced** | 98% | 97.5% | 96% |
| **Compact** | 97% | 96.5% | 93% |

Film grain and noise never come out that alike, even at the encoder's best setting. Such a source
is measured against what the best setting gives, so its limits are lower: down to the last column on
average, and half a percent less for a single stretch. In dark stretches the shadows are checked
separately.

A file is left as it is when the picture would lose more than that at every setting the encoder
allows; the compression page lists it as **The quality would drop at every allowed setting**.

When an update changes how the picture is judged, the files skipped under the old rule are looked
at again by themselves: the skips go with the update, so they are offered again, and with
**Existing Library** on, the next window queues them.

## Go back

Put the version you want in `compose.yml` instead of `latest`, for example
`ghcr.io/antresol-app/antresol-server:0.8.12`, and run `docker compose up -d`.
A newer version may upgrade the database so that an older one no longer runs with it, so it is
worth keeping a copy of the `antresol-config` volume before updating.
