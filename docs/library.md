# Folders and files

## Naming files

| What | Example |
| --- | --- |
| Film | `movies/Interstellar (2014)/Interstellar (2014).mkv` |
| Series | `series/Dark/Season 01/Dark S01E01.mkv` |
| Music | `music/Artist/2019 - Album/01 - Track.flac` |
| Book | `books/ebooks/Author - Title.epub` |
| Audiobook | `books/audiobooks/Author - Title/*.mp3` or one `.m4b` |
| Manga and comics | `books/manga/Series/Volume 01.cbz` |

The year in brackets helps find the right film. A poster and a backdrop can sit beside it:
`poster.jpg` and `fanart.jpg`.

## Your own description for a film

Put an `.nfo` file beside the film: `Film (2001).nfo`, or `movie.nfo` in a folder that holds only
this film. To keep what it says, add `<lockdata>true</lockdata>`:

```xml
<movie>
  <title>Summer 2019</title>
  <plot>Our trip to the lake.</plot>
  <genre>Home video</genre>
  <lockdata>true</lockdata>
</movie>
```

The server then does not look this film up on TMDB, does not translate it and does not search
subtitles for it by itself. Its title, description, genres and pictures stay as they are, also
after rescans. Searching for subtitles by hand still works.

- Films only.
- Adding the line to a film that already has a description keeps that description.
- To go back, remove the line: the next scan picks the change up.

## Your own folder names

**Settings → Server → Library → Server folders.**

- Pick which folder holds what. Each library can have several folders.
- Folders are inside the media folder that `compose.yml` mounts as `/media`.

![Library](images/guide/en/settings-library.png)

The same folders can be set in `.env` (`MOVIES_DIR`, `SERIES_DIR` and the others), but the choice
made in the interface wins.

## Scanning

The server checks the folders every 15 minutes by itself. To not wait:
**Library → Scanning → Rescan library** (the **Start** button).

## Description language

**Library → Library metadata language**: the language of titles and descriptions from TMDB. It
applies to new scans.

## Languages and voice-overs

**Settings → Server → Watching.**

- **My languages**: the languages the other settings offer. The first is the main one.
- **Favourite voice-overs**: the order cleaned voice-overs are made in; the first is the main one.
  The row is there while Russian is among My languages.
- **Quality away from home**: the cap on video quality away from home
  ([details](public-address.html#what-is-different-away-from-home)).

![Watching](images/guide/en/settings-watching.png)

## Temporary files on another disk

Playback segments and channel streams live in `tmp/antresol-hls` inside the media folder. To move
them, for example to a fast disk at `/scratch`:

1. Create the folder and let uid 1000 write to it:
   `sudo mkdir -p /scratch/antresol-hls && sudo chown 1000:1000 /scratch/antresol-hls`.
2. Next to `compose.yml`, create `compose.override.yml`:

   ```yaml
   services:
     antresol:
       environment:
         VAULT_TRANSCODE_DIR: /transcode
       volumes:
         - /scratch/antresol-hls:/transcode
   ```

3. Run `docker compose up -d`.

## The server on an SSD, the media on another disk

Keep the database and caches (`/config`, a few GB) on an SSD, and films, downloads and other large
files on the big disk. When both are on one hard drive, a download slows down every page.

With the standard `compose.yml` this is already so if Docker itself is on the SSD: `/config` is a
Docker volume, and `MEDIA_DIR` is your media disk. To choose the folder yourself:

1. Stop the server: `docker compose down`.
2. Make the folder and copy what is there now (skip the copy on a new install):

   ```sh
   sudo mkdir -p /opt/antresol/config
   docker run --rm --entrypoint cp -v antresol_antresol-config:/from:ro -v /opt/antresol/config:/to \
     ghcr.io/antresol-app/antresol-server:latest -a /from/. /to/
   sudo chown 1000:1000 /opt/antresol/config
   ```

   `docker volume ls` shows the volume's exact name.
3. Add `CONFIG_DIR=/opt/antresol/config` to `.env` and run `docker compose up -d`.

The old volume stays as a copy: remove it once everything works.

Cleaned voice-overs are large, so they belong on the media disk: `VAULT_CLEANED_AUDIO_DIR` in
`compose.yml`. If yours is older and has no such line, add it; the server moves the tracks itself.

## Paths: host and container

The server runs in a container and sees the media folder as `/media`. The host paths in `.env`
are `MEDIA_DIR` and `CONFIG_DIR`. Every `VAULT_*_DIR` variable is a path inside the container: `/tank/media/...`
does not exist there.
