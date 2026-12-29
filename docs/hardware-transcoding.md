# Hardware transcoding

When a device cannot play a file as it is, the server transcodes the video. A graphics card does
it many times faster than the processor. The image already has the Intel and AMD drivers; the
container only needs to be given the card.

## Intel or AMD

1. Uncomment the `devices` block in `compose.yml`.
2. Run `docker compose up -d`.

If `compose.yml` sets `user:`, also uncomment `group_add` and put the device's group number there:
`ls -ln /dev/dri/renderD128` (fourth column).

## NVIDIA

1. Install the
   [NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html)
   on the computer. Check: `docker run --rm --gpus all ubuntu nvidia-smi`.
2. Uncomment the `deploy` block in `compose.yml`.
3. Run `docker compose up -d`.

## Check

**Settings → Server → Processing → Transcoding.** The "Now" line shows which card is working, or
why there is none, with a ready fix. The same, in short, is under **Settings → Server → Health →
Graphics Card**.

![Processing: transcoding](images/guide/en/settings-processing.png)

There you can also:

- pick the acceleration by hand (Auto, Intel Quick Sync, VA-API, NVIDIA, Off);
- pick the card when there are several;
- turn HDR tone mapping on or off (without it HDR looks washed out on a normal screen; Intel and
  AMD do it on the graphics card);
- turn HEVC on or off for apps that play it;
- click **Test** after a fix.

If the card gives up on a file, transcoding carries on on the processor by itself.

## If the card failed its test

| What the page says | What to do |
| --- | --- |
| No access to `/dev/dri/renderD128` | Add the group number the page shows to `group_add`. `docker compose up -d`, **Test**. |
| The container does not see `/dev/dri/...` | Uncomment `devices`. On the computer, `ls /dev/dri` must list `renderD*`; if not, the kernel has no driver or the device is not passed into the virtual machine. |
| The graphics driver did not load | Name the driver in `.env`: `LIBVA_DRIVER_NAME=iHD` (newer Intel), `i965` (Intel before 2014) or `radeonsi` (AMD). |
| No NVIDIA driver in the container | Install the NVIDIA Container Toolkit and uncomment `deploy`. |
| The driver refused the encoder | The card cannot do this mode. Pick another under "Acceleration" (VA-API for Intel) or keep the processor. |
| The test did not finish in 20 seconds | The card is busy or the driver hung. **Test**. |

## In .env

Until something is changed on that page, `VAULT_HWACCEL` (`auto`, `qsv`, `vaapi`, `nvenc`,
`videotoolbox`, `none`) and `VAULT_HWACCEL_DEVICE` (for example `/dev/dri/renderD129`) apply.
**Use Startup Settings** puts their values back.

## What else is in Processing

The same page holds everything the server does to your files in the background:

- **Scrubbing Previews**: the pictures above the timeline when you seek. **Storage** is
  how much disk they may take (5–50 GB, counted as 1,000,000,000 bytes each); when it runs out,
  old ones make room for new ones.
- **Cleaned Voice-Overs**: the original speech is subtracted from the Russian voice-over. New files,
  what is being watched and the next episodes always come first. The older files are processed too,
  when **Heavy Tasks** lets the old library run; with **Clean the Whole Library** on, at any time
  nobody is watching. While someone is watching, only what is being watched and the next episodes
  are cleaned.
- **Local audio models** (under Cleaned Voice-Overs, off by default): stereo voice-overs over
  stereo originals are cleaned with a model that picks out the original speech, and audio tracks
  with no language tag get one by listening (only where the voice-over cannot be told without it; a
  language you set yourself always wins). About 160 MB is downloaded once; audio never leaves the
  server. A speech model run takes about half the length of the film on a fast computer and much
  longer on a small one, and needs about 1.8 GB of free memory; with less, the track waits.

Previews, cleaned voice-overs and compression take turns with the other heavy tasks in one queue, at
the lowest priority. **Settings → Server → Heavy Tasks** says when the old library is processed. How
much is already done and what each task is waiting for is on the **Library Processing** page
([Health and updates](updates.html#what-the-server-does-in-the-background)).
