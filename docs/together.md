# Watch Together

Up to four profiles of your server watch the same film or episode at the same time, each on their
own device, in step, and talk while they do. One of them pauses, rewinds or starts the next
episode, and it happens for everyone. Nobody needs an account anywhere else: only the profiles of
this server can be asked.

Voice needs a small extra service next to the server, which you add once (below). Until it
answers, the **Watch Together** button is hidden for everyone; an administrator is shown why and
the block to paste.

## How people use it

1. On a film or episode, or in the player, press **Watch Together**.
2. Tick the family members to ask and press the button that counts them. A profile that may not
   watch this title (its age limit, for a kid) is grey; tap it to see why.
3. They get a notification ("Mom invites you to watch Dune") and a banner if the app is open. The
   invitation stands for 30 minutes. Whoever accepts lands in the player at the place the others
   are at, not at the start.
4. Pause, seeking and the next episode are shared. Each person keeps their own audio track,
   subtitles and picture quality, and their own watch progress.
5. Anyone can leave without stopping the others. The session closes two minutes after the last
   person has left.

Kid profiles take part like the rest: a kid can ask only the profiles of its own Families, and is
never asked to a title its profile may not watch. Age limits and screen time work during the
session as they do otherwise.

If a microphone is not allowed, the film still plays together; the microphone icon is crossed out.
Without headphones the film can leak into the microphone: the apps cancel echo, but headphones are
best, on Android most of all.

## Adding the voice service

The voice service is the open-source LiveKit server in its own container. Add it to your
`compose.yml` under `services:`; an administrator can copy the block from the server with a key and
secret of its own already in it, and what follows is the same block:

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

Then `docker compose up -d`. Within half a minute the button appears. The key and secret are made
by the server and kept in its settings; the voice service and the server must hold the same pair,
so always paste the block the server shows rather than writing your own. When a new server
version names a newer voice service, it shows the block again; change the image line.

`VAULT_TOGETHER_RTC_URL=off` turns Watch Together off; see [All .env settings](configuration.md).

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
| No button | The voice service is not running or the server does not reach it: `docker compose ps`, then `docker compose logs together-voice`. An administrator is shown the reason where the button would be. |
| People at home hear each other, people outside do not | Ports 7881/tcp and 7882/udp are not forwarded to the computer, or a firewall holds them. |
| Joining works but there is no sound from one person | Their microphone is not allowed to the app or the browser; the film still plays together. |
| The film comes back from the speakers | Use headphones. |
| Not in step | A person's connection cannot keep the video up; the others wait for it, and after 20 seconds can carry on without them. |

If your internet provider gives the computer no public address of its own (CGNAT) or you cannot
forward ports, only people on the home network can use voice; a VPN into the home network (see
[Public address and remote access](public-address.md)) puts the others on it.
