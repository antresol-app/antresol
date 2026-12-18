# Watch Together

Up to four profiles of your server watch the same film or episode at the same time, each on their
own device, in step, and talk while they do. One of them pauses, rewinds or starts the next
episode, and it happens for everyone. Nobody needs an account anywhere else: only the profiles of
this server can be asked.

Voice needs a small extra service next to the server, which you add once (below). Watch Together
is off until the server is told where that service is (`VAULT_TOGETHER_RTC_URL`): without it
nothing of it shows, for anyone, and the server does nothing for it. Once the service answers, the
**Watch Together** button appears. An administrator finds the block to paste, and whether the
server finds the service, in **Settings → Server → External Services → Watch Together**.

## How people use it

1. On a film or episode, or in the player, press **Watch Together**.
2. Tick the family members to ask and press the button that counts them. A profile that may not
   watch this title (its age limit, for a kid) is grey; tap it to see why.
3. They get a notification ("Mom invites you to watch Dune") and a banner if the app is open; whoever
   [linked Telegram](mail.html#telegram) gets the invitation there right away, with a **Join**
   button that opens the app, or the web player where there is no app. The
   invitation stands for 30 minutes. Whoever accepts lands in the player at the place the others
   are at, not at the start.
4. Pause, seeking and the next episode are shared. Each person keeps their own audio track,
   subtitles and picture quality, and their own watch progress.
5. Anyone can leave without stopping the others. The session closes two minutes after the last
   person has left.

Being in a session means being in its voice room. Whoever closes the app, or loses the connection,
without pressing **Leave** drops out of the room; after a minute and a half out of it (two minutes
after joining at the earliest) the server counts them as gone, as if they had left, and the others
see it. When nobody is left in the room the session ends at once. A short blink, a switch to
another app or a reconnect does not count. While the server cannot ask the voice service who is in
the room, nobody is counted out. Whoever was counted out can come back through the invitation or
the banner as long as the session lives.

Kid profiles take part like the rest: a kid can ask only the profiles of its own Families, and is
never asked to a title its profile may not watch. Age limits and screen time work during the
session as they do otherwise.

If a microphone is not allowed, the film still plays together; the microphone icon is crossed out.
Without headphones the film can leak into the microphone: the apps cancel echo, but headphones are
best, on Android most of all.

## Adding the voice service

The voice service is the open-source LiveKit server in its own container. Add it to your
`compose.yml` under `services:`; an administrator can copy the block from **Settings → Server →
External Services → Watch Together** with a key and secret of its own already in it, and what
follows is the same block:

```yaml
  together-voice:
    image: livekit/livekit-server:v1.14.1
    network_mode: host
    environment:
      LIVEKIT_CONFIG: |
        port: 7880
        rtc:
          tcp_port: 7881
          udp_port: 7882
          use_external_ip: true
          advertise_internal_ip: true
        keys:
          "API_KEY": "API_SECRET"
    mem_limit: 512m
    restart: unless-stopped
```

and in the Antresol service, so the server can reach it:

```yaml
    environment:
      VAULT_TOGETHER_RTC_URL: http://host.docker.internal:7880
    extra_hosts:
      - "host.docker.internal:host-gateway"
```

Then `docker compose up -d`. Within half a minute the server finds the service (the settings card
says **Found**) and the button appears. The key and secret are made
by the server and kept in its settings; the voice service and the server must hold the same pair,
so always paste the block the server shows rather than writing your own. When a new server
version names a newer voice service, it shows the block again; change the image line.

Many home routers do not loop a device on the home network back to the home's public address (no
"hairpin" NAT). On such a router the voice service cannot check its own public address and logs
`could not validate external IP`; that is harmless. Without `advertise_internal_ip: true` it would
then offer only the public address, which devices at home cannot reach; with it, both the public and
the LAN address are offered, so voice works at home and away.

There is no default address: without `VAULT_TOGETHER_RTC_URL` (or with it empty or `off`) Watch
Together is off. See [All .env settings](configuration.md).

### Ports

Forward two ports on the router to the computer that runs the voice service: **7881/tcp** and
**7882/udp**. The voice travels there directly between each phone and the service, not through
the server's web address. UDP gives the best result; 7881/tcp is the way in for a network that
blocks UDP. Without them people outside your home network cannot hear the others; people at home
still can.

### Why the host network

`network_mode: host` lets the voice service see the computer's real addresses. It offers the
address of the home network to phones on your Wi-Fi and the public one to everyone else. Most
routers cannot route a request from inside to their own public address (no hairpin NAT), and in a
container with its own network the service would offer an address nobody can reach. That is also
why the ports above are the computer's own: nothing maps them.

### The proxy

Setting up a call goes through the same address as the rest of the web interface
(`/api/together/rtc`), so no new name or port is needed there. It is a WebSocket: Caddy, Nginx
Proxy Manager and Traefik pass it as it is; for nginx add to the `location /` block of
[Public address and remote access](public-address.md):

```nginx
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $connection_upgrade;
```

(with `map $http_upgrade $connection_upgrade { default upgrade; '' close; }` in the `http` block).

## If it does not work

| What you see | What to do |
| --- | --- |
| No button | `VAULT_TOGETHER_RTC_URL` is not set, or the voice service is not running or the server does not reach it: `docker compose ps`, then `docker compose logs together-voice`. An administrator sees the status and the reason in **Settings → Server → External Services → Watch Together**. |
| People at home hear each other, people outside do not | Ports 7881/tcp and 7882/udp are not forwarded to the computer, or a firewall holds them. |
| Joining works but there is no sound from one person | Their microphone is not allowed to the app or the browser; the film still plays together. |
| The film comes back from the speakers | Use headphones. |
| Not in step | A person's connection cannot keep the video up; the others wait for it, and after 20 seconds can carry on without them. |
| The voices come late | Every device in the voice reports its audio every 5 s; the server's log has one `together diag` line per report (below). |

If your internet provider gives the computer no public address of its own (CGNAT) or you cannot
forward ports, only people on the home network can use voice; a VPN into the home network (see
[Public address and remote access](public-address.md)) puts the others on it.

**The `together diag` line.** While a device is in the voice it posts its audio's state to
`POST /api/me/together/{id}/diag` (a joined member only, one report every 4 s at most), and the server logs it
as one line with the session's id and the profile's id, never a name:

```
INFO together diag session=12 user=3 platform=ios in=MicrophoneBuiltIn out=BluetoothA2DPOutput mode=Default rate=48000 eng_out=48000 eng_in=48000 io_ms=5 in_lat_ms=10 out_lat_ms=182 echo_in=true echo_on=false erl=- erle=- vp=off cand=host proto=udp rtt_ms=13 out_pkts=2500 out_rtt_ms=14 voices="jb=60/40 po=- e2e=150 lost=0 conc=120/480000 emit=480000"
```

`in`, `out`, `mode`, `rate`, `io_ms`, `in_lat_ms`, `out_lat_ms`: the device's audio route (iOS port types),
its mode, sample rate, I/O buffer and input and output latency (`eng_out`, `eng_in`: the rates the voice
engine's graph was connected at on iOS; one that differs from `rate` is a graph left at an old route's rate) (a browser gives its audio context's rate,
base and output latency and the microphone's latency). `echo_in`: the echo-cancelled input asked for (iOS)
or the browser's echo cancelling; `echo_on`: the system's echo-cancelled input in force (iOS turns it off on a
headset route); `erl`, `erle`: the echo canceller's return loss and its enhancement in dB, where given. `vp`: the platform's voice processing (on, off, bypassed). `cand`,
`proto`, `rtt_ms`: the connection's candidate type and protocol (`udp`; `tcp` means the media fell back to
TCP) and its round trip. `out_pkts`, `out_rtt_ms`: the microphone's packets sent and their round trip. Each
incoming voice in `voices`: the jitter buffer's mean and target delay over the last 5 s (`jb`), the
playout's mean delay (`po`, where the platform gives it), the estimated mouth-to-ear by the sender's clock
(`e2e`), the packets lost, the concealed samples of all received, and the samples played. `-`: not known.

## For app developers: the data channel

The apps keep one shared place in step over the data channel of the voice room (reliable, in order per
sender); the server is the authority. A message is one JSON object in UTF-8 with its kind in `t`. A
message of an unknown `t`, and fields a client does not know, are ignored. The web client
(`web/src/together/`) is the reference: `protocol.ts` (messages), `sync.ts` (the numbers),
`engine.ts` (the rules below), `ducking.ts`.

### Messages

| `t` | Other fields | Sent by | Meaning |
| --- | --- | --- | --- |
| `state` | `s`: a state (below); `server`: `true`, optional | whoever plays, pauses, seeks or moves to another title; and a client whose put the server turned down (`server: true`) | The shared place changed. `server: true` marks the server's own state, passed on by the loser of a tie. |
| `react` | `e`: one of ❤️ 😂 😮 😢 👏; `by`: profile id | whoever reacts | A reaction. It floats up at the left edge on every screen for 2 s, the sender's own too. |
| `wait` | `by`: profile id; `waiting`: boolean | a client that cannot show a picture | `waiting: true`: everyone else pauses and shows "Waiting for <name>". `waiting: false`: it is ready; everyone goes on. |
| `hello` | none | a client that has just joined the room | The newcomer asks for the place. Every client answers with the `state` it holds (without `server`). |

A **state** has these fields; a field left out reads as its default (`0`, `false`, rate `1`):

| Field | Meaning |
| --- | --- |
| `itemId` | The title (library item id). `0`: the session's own. A different one moves everybody to it (the next episode). |
| `position` | Seconds on the whole title, all parts together (not the part's own clock). |
| `rate` | Playback speed, `1` (the server accepts 0.25 to 4). |
| `playing` | Whether it plays. |
| `atMs` | The server's clock (ms) at which `position` was reached. |
| `by` | Profile id of the one who made the change (the server sets it from the caller). |
| `seq` | Integer that orders changes. |

Where the title is now: `position` when it is paused; else `position + max(0, now − atMs) / 1000 × rate`,
with `now` the server's clock as this device estimates it (`GET /api/me/together/clock`: the median of
`serverMs − (sent + received) / 2` over five round trips; the join's own `serverMs` until then). It is
held to the title's length minus half a second.

### Seq and ordering

1. **Seq held.** A device keeps the highest `seq` that the server or a peer is known to hold, and numbers
   its own changes above it and above the ones it has put and not yet had answered, so several in a
   row (a scrub) take one seq each.
2. **Taking a state.** A state is taken when its `seq` is above the one held; one below is ignored. At
   the **same** `seq` a state is taken only when it is the server's: a `state` marked `server: true`, or
   the answer of `GET /api/me/together/{id}` (its `state`) when it differs from the one held. A state of
   the same `seq` from a peer that is not marked is ignored: two devices that put the same `seq` at once
   are decided by the server, in the same way for everyone.
3. **Telling.** A change is held on this device, sent on the channel at once and put to the server
   (`PUT /api/me/together/{id}/state`) in parallel; the room does not wait for the server. The server
   keeps the first of two with the same `seq`.
4. **Turned down.** The answer `409` carries the server's state. The loser takes it (the tie rule
   above) and sends it on the channel as `{"t": "state", "s": <that state>, "server": true}`, so the third
   device that took the loser's state first ends on the same one.
5. **Another title** (the next episode) is put to the server first and sent on the channel after the
   server took it. `403` means a profile in the session may not watch it (or it is no neighbour of the
   title): nobody goes. The title is over on every screen, so the room's place is put as `playing: false`
   at the end (`position` at the end of the title), and the device that was refused says why once.
6. **The server cannot be reached** (no answer, or a `5xx`). The change is still followed here, but it uses
   up no `seq` (the next one takes the same number), and the last such change is kept. After the next
   successful sync the server's place is looked at: if the server has a higher `seq` and a later `atMs`
   than the kept change, the server's is taken and the kept change is dropped; else the kept change is put
   again (its position moved on to now if it plays).
7. **The room is lost.** Join again with `POST /api/me/together/{id}/join` for a fresh token, waiting 2, 5,
   10, 20 and then 30 s between tries, for as long as the session lives (stop on `403`, `404`, `410`).
   Meanwhile ask for the session (`GET /api/me/together/{id}`) every 5 s and follow its `state` (rule 2:
   at the same `seq` it wins). Show a quiet "No connection". When the room is back: `GET` once more and
   send `hello`.
8. **Joining.** Take the session's state with `GET` (not only the join's older answer), start the picture
   at the place it gives, and send `hello` when the room is joined. A newcomer **never puts a place of its
   own** because it came in: it only follows (below). The microphone is asked for after the room is
   joined; the room works while the prompt is open.

### Staying in step

A device that has a picture follows the place it holds:

- under 150 ms of drift: nothing;
- 150 ms to 2 s: playback speed 0.95 when ahead, 1.05 when behind, back to 1.0 under 50 ms (set the
  speed again after every new source: a part, a restarted transcode: the player resets it);
- over 2 s: seek to where the title should be, at most once every 3 s;
- not while the picture is loading or buffering, and never in a player that is stopped by something of its
  own (an error, a kid's screen time, a tap awaited).

A title that has ended stays at its end: it is not played again and not sought, unless the room's place goes
back (then it seeks and plays).

### Ready and wait

- **A stall.** A device that waits for data for more than a second after its first picture, and has the
  room, sends `wait` with `waiting: true`; everyone pauses and shows "Waiting for <name>". When the data
  is there it **first** puts a new state (its own position, the shared `playing`) and then sends `wait`
  with `waiting: false`, so nobody has to seek over the time the wait took. A `wait` that could not be
  sent (no room) is not counted as sent.
- **A film not started yet.** When the session's place is still the host's opening state (paused, at most
  seq 1), each device says `waiting: true` as soon as it is in the room and has no picture yet, and
  `waiting: false` at its first picture (a device that already has one says just `waiting: false`). The host
  starts the film (puts `playing: true`) only when everyone who has joined has said `waiting: false`.
  A newcomer's `hello` is answered with this status too.
- **A film under way.** The first load (joining late, the next episode) is **not** a stall: nothing is sent
  about it. The device follows once it has its first picture.
- After 20 s of waiting a device offers "Start without them": it stops waiting for those named and puts a new
  state (its own position, playing). Somebody who has left the room is no longer waited for.
- Profiles are told apart by the **room identity** (what the token carries); the names may repeat. `by`
  in `react` and `wait` is the profile id.

### Play, pause and the system controls

A play or pause of the player that the app did not cause itself (a button, a headset, a media key, the lock
screen, the picture-in-picture window) is the viewer's: put it as a new state. What the app itself does to
follow the room (a pause for a wait, a seek, a play) is not.

### Ducking

The film is turned down by 12 dB (a gain of 0.251) within 150 ms while another voice is louder than 0.04 (RMS
of the incoming track, 0 to 1, held 200 ms) and has stayed so for 200 ms without a gap (a short leak of the
film through somebody's microphone is not speech), and back within 600 ms after 0.8 s of quiet. Your own
voice turns your own film down by 6 dB (0.5) at once. Nothing pauses while people talk.
