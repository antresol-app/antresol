---
title: Apps
---

# Apps and TV sign-in

Every app connects to your own server. [Install the server](install.html) first.

## Browser

Nothing to install. At home, open `http://antresol.local:8420` on any computer, phone or TV with
a browser.

## Android and Android TV

One app for phones, tablets and TVs. It is in closed testing on Google Play:

1. Join the [antresol-test](https://groups.google.com/g/antresol-test) group.
2. With the same Google account, accept the invitation:
   [play.google.com/apps/testing/app.antresol.mobile](https://play.google.com/apps/testing/app.antresol.mobile).
3. Install Antresol from Google Play. Updates come from there too.

<a href="https://play.google.com/apps/testing/app.antresol.mobile"><img class="badge" src="images/site/badge-play-en.png" alt="Get it on Google Play" height="54" style="height:54px"></a>

Without Google Play, take the APK: [for phones and tablets](https://github.com/antresol-app/antresol-android/releases/latest/download/antresol-mobile-1.0.0.apk),
[for Android TV](https://github.com/antresol-app/antresol-android/releases/latest/download/antresol-tv-1.0.0.apk).

## iPhone, iPad and Apple TV

<a href="https://apps.apple.com/app/id6828607235"><img class="badge" src="images/site/badge-appstore-en.svg" alt="Download on the App Store" height="54" style="height:54px"></a>

## Mac

Beta in TestFlight. For an invitation, open an
[issue](https://github.com/antresol-app/antresol/issues/new) with your Apple ID's e-mail address.

## How an app finds the server

At home, by itself: the server shows up in the list on first launch. Away from home, enter the
server's [public address](public-address.html).

If an app at home does not see the server, see [Troubleshooting](troubleshooting.html#apps-do-not-find-the-server).

## Signing in on a TV

No typing passwords with a remote:

1. Open Antresol on the TV. It shows a QR code and a 6-character code.
2. Scan the QR code with the phone's camera. Or open `http://<server>:8420/pair` on the phone and
   enter the code.
3. Confirm: the TV opens the chosen profile.

If you are a member of a Family profile, the phone asks **Sign in on the TV as**: yourself or the
Family. When a TV switches to a profile with a password, it shows a QR code for that profile;
confirm it on that person's phone (for a Family, on any adult member's phone) or enter the
password. **Settings → Server → Profiles → TV sign-in** chooses whether TVs ask on every switch
(the default) or remember everyone who signed in; switching from a kid profile to an adult one
always asks.

![Sign In on a TV](images/guide/en/pair.png)

## Updates of the apps and "too old"

The server tells the apps two things at `GET /api/about`:

- `androidApp`: the Android apps' latest release, read by the server from the latest GitHub release
  of `antresol-android` (at most every 6 hours; the devices never ask GitHub themselves):
  `{"version": "1.0.0", "versionCode": 93, "tvVersionCode": 1000093, "page": "…"}`. An app with an
  older version code shows **Update available** on Home. The release's text must carry a line
  `versionCode: 93` (the version code of its APKs); a release without it is not offered.
- `minClientProto`: the lowest client protocol level of each platform
  (`ios`, `ipados`, `tvos`, `android`, `androidtv`).

Each app sends its level in a header: `X-Antresol-Client: androidtv/1.0.0 proto=1`. An app below
its platform's level gets `426 Upgrade Required` with
`{"error": "client_too_old", "platform": "androidtv", "proto": 1, "min": 2}` on every `/api/` call
(`/api/about` and `/api/health` still answer) and shows a full screen **Update Antresol**. A request
without the header (a browser, Jellyfin clients, older builds) is never refused.

### When to raise a level

Raise a platform's level in `minClientProto` (`internal/api/client_proto.go`) only when the server
stops serving something that platform's older apps need: a removed route or field, a changed shape.
Release the apps that speak the new level first and wait until most devices have updated; then
release the server. Everything else (a new route, a new field the old apps ignore) needs no change.
The apps' own level is `CLIENT_PROTO` in each app; raise it together with the server's.

## Devices

The apps and browsers a profile is signed in on are listed in **Settings → My Settings → Apps &
Devices → Devices**. Any of them can be signed out with **Sign Out on Device**: it asks to sign in
again.

The administrator sees every profile's devices: **Settings → Server → Profiles → Devices of All
Profiles**.

## The calendar of new episodes

Mark a series "Watching" or "Want to watch" and its new episodes show up in the **Calendar**. Open
it with the **Calendar** button in the header of the **Shows** section, or from the **Coming up**
shelf on Home. The calendar shows a week or a month; "available" is next to episodes you can
already watch.

## Music apps and book readers

Antresol speaks Subsonic (music) and OPDS (books).

1. **Settings → My Settings → Apps & Devices → App Password**: create a password.
2. In the app, enter the server's address, the profile name and this password.
   For readers the catalogue address is `http://<server>:8420/opds`.
