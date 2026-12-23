// Full-screen video player with Apple TV–style controls. The engine lives in
// usePlayback (sessions, seeking, recovery), saving in useProgress and the
// shortcuts in usePlayerKeys; this file is the picture and the controls.
//
// Multi-part movies play their parts in a row on one timeline. Subtitles are
// drawn by the player itself (HLS streams start mid-file, so the cue times
// need the session offset), which also keeps them on screen in the player's
// own full-window mode — the only full screen an iPhone offers a web page
// without dropping them. On AirPlay (Safari) they stay on the page: the
// player says so (see airplay.ts for how the receiver gets the stream).
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { getItem, getPlaybackPrefs, imageUrl, inviteTogether, setSubtitleOffset } from '../api/client'
import { queueRemember } from './rememberQueue'
import type { TrackActionItem } from '../addons/registry'
import type { MediaFile, PlaybackPrefs, PlayRequest, PlayResponse, SendToPayload, SubTrack, TogetherJoin, TrackChoice, TrackPrefs } from '../api/types'
import { Icon } from '../components/Icon'
import { FamilyMarks, ReturnPill } from '../components/FamilyMarks'
import { useFamily } from '../components/FamilyProgress'
import { Scrubber } from './Scrubber'
import { SendToTV } from './SendToTV'
import { useTrickplay } from './trickplay'
import { hasPlace, heldPosition, useReturnPoint, type FamilyPlace, type Hold } from './familyMarks'
import { activeCues, clock, langKey, type Cue } from './timeline'
import { followSubtitles } from './subtitleFollow'
import { asPrefs, choiceOf, offsetCueTime, pickAudio, pickSubtitle } from './trackPrefs'
import { clampSubtitleOffset, useSubtitleOffset } from './useSubtitleOffset'
import look from './SubtitleLook.module.css'
import { QualityMenu, saveQuality, savedQuality, StreamQualityMenu } from './QualityMenu'
import { TrackMenu } from './TrackMenu'
import { VolumeControl } from './VolumeControl'
import { useVolume } from './useVolume'
import { SubtitleSearchSheet, tracksNotRefreshed, type SubtitleLang } from './SubtitleSearchSheet'
import { usePlayerTrackActions } from './trackActions'
import { Button } from '../ui/Button'
import { IconButton } from '../ui/IconButton'
import { SheetContainer } from '../ui/Sheet'
import { useSession } from '../state/session'
import { useScreenGuard } from '../state/screenTime'
import { useCaps } from './useCaps'
import { usePlayback, type PlaybackTransport } from './usePlayback'
import { usePlayerKeys } from './usePlayerKeys'
import { SkipControls, SkipMenu } from './SkipControls'
import { useAutoSkip } from './useAutoSkip'
import { segmentAt, usableSegments } from './skipSegments'
import { useProgress } from './useProgress'
import styles from './VideoPlayer.module.css'
import { audio } from './audio/engine'
import { airplaySupported, type WirelessVideo } from './airplay'
import { Spinner } from '../ui/Spinner'
import { Toast } from '../ui/Toast'
import { useT } from '../i18n'
import { startTogether, useTogetherConfig } from '../together/access'
import { InviteSheet } from '../together/InviteSheet'
import { Reactions } from '../together/Reactions'
import { TogetherCapsule } from '../together/TogetherCapsule'
import { TogetherOverlay } from '../together/TogetherOverlay'
import { useTogether } from '../together/useTogether'

export interface UpNext {
  /** The episode's item id: «Смотреть вместе» tells the others where the session goes on. */
  id?: number
  /** «С1 Э4» */
  code: string
  title: string
  image?: string
  play: () => void
}

export interface VideoPlayerProps {
  /** Item the progress belongs to (movie or episode). */
  itemId: number
  title: string
  subtitle?: string
  artwork?: string
  parts: MediaFile[]
  /** Where to start, seconds on the whole timeline. */
  startSec: number
  next?: UpNext
  /** Leave the player (progress is already saved). */
  onClose: () => void
  /** Starts a session for a part (remote playback); default /api/play. */
  start?: (file: MediaFile, body: PlayRequest) => Promise<PlayResponse>
  /** Shown under the spinner while the video is loading (stream buffering). */
  waitingNote?: ReactNode
  /** The video started or stopped waiting for data. */
  onWaitingChange?: (waiting: boolean) => void
  /** A remote stream: a slow start or a stall is the source, not the device. */
  slowSource?: boolean
  /** Bytes the stream has so far (growing = data still comes). */
  sourceProgress?: () => number
  /** Extra controls at the right of the top bar (e.g. «Оставить на сервере»). */
  topActions?: ReactNode
  /**
   * A sheet over the player (a stream's «Другой источник» picker), drawn
   * inside the player's root so it shows in full screen too: `root` is
   * the Sheet's container, `position` the profile's own place now
   * (seconds; the one held during a family jump).
   */
  overlay?: (root: HTMLElement | null, position: () => number) => ReactNode
  /** A sheet is over the player (`overlay`): the controls and the cursor stay. */
  overlayOpen?: boolean
  /** A stream: a source through a proxy, not a library file (see usePlayback). */
  stream?: StreamPlayback
  /** Keyboard shortcuts off (a sheet over the player has the keys). */
  suspendKeys?: boolean
  /**
   * The profile's track defaults, what it chose in this series and the
   * files' subtitle offsets (GET /api/items/{id}/track-prefs); without it
   * (a stream) the player asks for the profile's defaults itself.
   */
  tracks?: TrackPrefs
  /**
   * What the addons' track actions (the audio menu's last rows) are of: the
   * movie, or the series of an episode (none while a stream plays).
   */
  trackActionItem?: TrackActionItem
  /**
   * Saves the position somewhere else than the library's /api/progress (an
   * addon's input: its own route, which saves the item's progress itself).
   */
  saveProgress?: (positionMs: number, durationMs: number, keepalive: boolean) => Promise<void>
  /**
   * What «Продолжить на TV» sends: a library movie or episode, or an addon's
   * title (its x/app play ref). Without it the player has no such button; with
   * it the button is there while the profile has a TV to send to.
   */
  sendTo?: SendToPayload
  /**
   * «Смотреть вместе»: with it the player offers it (a library movie or episode); `join` is the session this
   * player comes into (the answer of its join), `goToItem` is where the page goes when the session moves on to
   * another title (the next episode).
   */
  together?: {
    /** What the invitation sheet names under its title: «С1, Э5 · Хорошая жизнь · Миллиарды», or the movie's title (together/itemLine). */
    line?: string
    /** Why the session of the address could not be joined: the title plays alone and says so. */
    notice?: string
    join?: TogetherJoin
    joinedAt?: number
    goToItem: (itemId: number) => void
    /** The viewer opened a session from this player (its id), or left or lost it (0): the page keeps it on the address of the next episode. */
    onSession?: (sessionId: number) => void
  }
}

export interface StreamPlayback {
  /** Closes the proxy session (the play answer's `session`). */
  stop: (session: string, keepalive?: boolean) => Promise<void>
  /** The source quality asked for first («1080p»; '' = the server's default). */
  initialQuality?: string
  /** Saves the position (instead of the library's progress). */
  saveProgress: (positionMs: number, durationMs: number, keepalive: boolean) => Promise<void>
  /** «Другой источник»: the picker again. */
  onOtherSource: () => void
  /** The source quality changed (to remember it with the progress). */
  onQuality?: (q: string) => void
}

/** «Другое качество» after a failure: the next quality of the list (wrapping), '' when there is no other. */
export function otherQuality(options: string[], current: string): string {
  if (options.length < 2) return ''
  const i = options.indexOf(current)
  return options[(i + 1) % options.length]!
}

const HIDE_AFTER_MS = 3000
const UP_NEXT_SEC = 30
const SKIP = 10

const PREF = {
  sub: 'vault.player.subLang',
  audio: 'vault.player.audioLang',
}

function pref(k: string): string | null {
  try {
    return localStorage.getItem(k)
  } catch {
    return null
  }
}
function setPref(k: string, v: string) {
  try {
    localStorage.setItem(k, v)
  } catch {
    /* private mode */
  }
}

type WebkitVideo = HTMLVideoElement & {
  webkitSupportsPresentationMode?: (m: string) => boolean
  webkitSetPresentationMode?: (m: string) => void
}
type WebkitDocument = Document & {
  webkitFullscreenEnabled?: boolean
  webkitFullscreenElement?: Element | null
  webkitExitFullscreen?: () => void
}
type WebkitElement = HTMLElement & { webkitRequestFullscreen?: () => void }

const doc = () => document as WebkitDocument
const fullscreenElement = () => doc().fullscreenElement ?? doc().webkitFullscreenElement ?? null
/** Element full screen (desktop, iPad). An iPhone has none: the player already fills the window. */
const fullscreenSupported = () => typeof document !== 'undefined' && Boolean(doc().fullscreenEnabled || doc().webkitFullscreenEnabled)

/** Until the profile's defaults are known (or an older server has none): this device's choices, the file's defaults. */
const NO_PREFS: PlaybackPrefs = { audioLangs: [], subMode: 'off', subLangs: [], subSize: 'm', subBackground: 'translucent', custom: false }


/** What the viewer chose in this player (it outranks what was remembered). */
interface Chosen {
  audio?: TrackChoice
  /** 'off': subtitles turned off. */
  sub?: TrackChoice | 'off'
}

export function VideoPlayer({
  itemId,
  title,
  subtitle,
  artwork,
  parts,
  startSec,
  next,
  onClose,
  start,
  waitingNote,
  onWaitingChange,
  slowSource,
  sourceProgress,
  topActions,
  overlay,
  overlayOpen = false,
  stream,
  suspendKeys = false,
  tracks,
  trackActionItem,
  saveProgress,
  sendTo,
  together,
}: VideoPlayerProps) {
  const t = useT()
  const caps = useCaps()
  const rootRef = useRef<HTMLDivElement>(null)
  const videoRef = useRef<HTMLVideoElement>(null)
  const pointerType = useRef('mouse')
  const closing = useRef(false)
  const [upNextDismissed, setUpNextDismissed] = useState(false)
  const finishRef = useRef<() => void>(() => {})
  // The profile's defaults: handed over with the item, else asked for (a stream).
  const [prefs, setPrefs] = useState<PlaybackPrefs>(tracks?.prefs ?? NO_PREFS)
  const prefsRef = useRef(prefs)
  prefsRef.current = prefs
  // The audio of the part that played last, carried to the next one by
  // title, then language (a part orders its tracks its own way).
  const lastAudio = useRef<TrackChoice | undefined>(undefined)
  /** The audio a part starts with: the voice that played, the series' one, this device's or the profile's language (trackPrefs). */
  const audioFor = (file: MediaFile) =>
    pickAudio(file.audio ?? [], { series: lastAudio.current ?? tracks?.series?.audio, prefs: prefsRef.current, device: pref(PREF.audio) })
  const [initialQuality] = useState(savedQuality)
  // «Смотреть вместе»: the film's gain from ducking (a ref: it moves with every step of a ramp), and the session's
  // hands, which the player gives to the engine once it has them (usePlayback is called first)
  const gainRef = useRef(1)
  const advancing = useRef(false)
  /** The player pauses itself on its way out or to the next episode: the session is not told that is a pause of the viewer's. */
  const leavingRef = useRef(false)
  const togetherRef = useRef<{ transport: (e: PlaybackTransport) => void } | null>(null)

  const p = usePlayback({
    videoRef,
    parts,
    startSec,
    caps,
    audioFor,
    initialQuality,
    onFinished: () => finishRef.current(),
    onTransport: (e) => togetherRef.current?.transport(e),
    start,
    slowSource,
    sourceProgress,
    stream: stream ? { stop: stream.stop, initialQuality: stream.initialQuality } : undefined,
  })
  // a jump to another profile's place is only looked at until it plays on (useProgress)
  const holdRef = useRef<Hold | null>(null)
  const save = useProgress({ itemId, absRef: p.absRef, durRef: p.durRef, playing: p.playing, saver: saveProgress ?? stream?.saveProgress, holdRef })
  // «Экранное время» of a kid: a toast five minutes before the end, a
  // friendly stop at it (the server stops the stream there anyway)
  const kid = Boolean(useSession().user?.isKid)
  const screenGuard = useScreenGuard(kid && !stream, t('player.screen.overFallback'))
  // a layout effect: the stop card and the pause land in the same commit, so
  // the card is never on screen while the video still plays (and the hold below
  // is armed) in the gap before a passive effect would run
  useLayoutEffect(() => {
    const v = videoRef.current
    if (!screenGuard.over || !v) return
    v.pause()
    // nothing plays on after the stop: not the media keys, not a tap
    const hold = () => v.pause()
    v.addEventListener('play', hold)
    return () => v.removeEventListener('play', hold)
  }, [screenGuard.over])
  // a refused play or stream: was it the time?
  const refreshScreen = screenGuard.refresh
  useEffect(() => {
    if (p.error) refreshScreen()
  }, [p.error, refreshScreen])
  const waitingNow = p.waiting && !p.needsTap && !p.error
  const waitingCb = useRef(onWaitingChange)
  waitingCb.current = onWaitingChange
  useEffect(() => waitingCb.current?.(waitingNow), [waitingNow])

  const close = useCallback(async () => {
    if (closing.current) return
    closing.current = true
    leavingRef.current = true
    videoRef.current?.pause()
    await Promise.race([save({ final: true }), new Promise((r) => setTimeout(r, 1500))])
    p.stop()
    if (fullscreenElement()) await document.exitFullscreen?.().catch(() => {})
    onClose()
  }, [onClose, p, save])

  finishRef.current = () => {
    if (next && !upNextDismissed) void playNextEpisode(true)
    else void save({ finished: true }).then(() => close())
  }
  /**
   * The next episode. In a session the server is asked first: it may refuse (one of those watching may not watch
   * it), and then nobody moves: this player stays and says why (false). `finished` marks this title watched, only
   * once it is left: the mark ends the saving of its position.
   */
  async function playNextEpisode(finished: boolean) {
    if (!next || advancing.current) return
    advancing.current = true
    try {
      if (next.id) {
        const r = await tg.announceItem(next.id)
        if (!r.go) {
          // the room stops at the end of this title (the engine put it); this player stays and says why, once
          leavingRef.current = false
          setUpNextDismissed(true)
          say(r.reason)
          void save()
          return false
        }
      }
      // not awaited: the room is on the next title already and would pull this player back to its start
      if (finished) void save({ finished: true })
      next.play()
    } finally {
      advancing.current = false
    }
  }

  // ---------- controls visibility ----------
  const [visible, setVisible] = useState(true)
  const [menuOpen, setMenuOpen] = useState(false)
  const [findingSubs, setFindingSubs] = useState(false)
  // the addons' rows of the track menu: a library movie or episode (none for a stream; kids none)
  const trackActions = usePlayerTrackActions(stream ? undefined : trackActionItem)
  const trackSheetOpen = Boolean(trackActions.node)
  const [scrubbing, setScrubbing] = useState(false)
  const hideTimer = useRef<number | undefined>(undefined)
  const poke = useCallback(() => {
    setVisible(true)
    window.clearTimeout(hideTimer.current)
    hideTimer.current = window.setTimeout(() => setVisible(false), HIDE_AFTER_MS)
  }, [])
  useEffect(() => () => window.clearTimeout(hideTimer.current), [])

  // ---------- «Семья»: the other profiles' places on the timeline ----------
  // (library items only: a stream or a remote one has no family progress)
  const { user } = useSession()
  const family = useFamily(itemId, !stream && !user?.isKid)
  const places = useMemo<FamilyPlace[]>(
    () =>
      family
        .filter((m) => hasPlace(m, itemId) && m.positionMs > 0)
        .map((m) => ({ member: m, at: m.positionMs / 1000, label: clock(m.positionMs / 1000) })),
    [family, itemId],
  )
  const ret = useReturnPoint<number>()
  const jumpToPlace = (pl: FamilyPlace) => {
    // a second jump keeps the way back to where this profile was before the first
    const mine = ret.back?.to ?? holdRef.current?.pos ?? p.absRef.current
    holdRef.current = { pos: mine, from: pl.at }
    ret.offer(mine, clock(mine))
    p.seek(pl.at)
    poke()
  }
  const returnBack = () => {
    if (!ret.back) return
    holdRef.current = null
    p.seek(ret.back.to)
    ret.clear()
    poke()
  }
  const seek = (sec: number) => {
    ret.clear()
    p.seek(sec)
  }
  const skipBy = (d: number) => {
    ret.clear()
    p.skip(d)
  }

  // «Смотреть вместе»: the sheet of people is open
  const [togetherSheet, setTogetherSheet] = useState<'invite' | null>(null)
  // where the sheet says the session goes on from: the place when it was opened (the picture keeps playing under it)
  const [inviteAt, setInviteAt] = useState(0)
  const shown =
    visible || !p.playing || menuOpen || scrubbing || Boolean(p.error) || p.needsTap || findingSubs || trackSheetOpen || overlayOpen || Boolean(ret.back) || togetherSheet !== null

  // ---------- volume ----------
  const { volume, muted, changeVolume, toggleMute, apply: applyVolume } = useVolume(videoRef, gainRef)

  // ---------- «Смотреть вместе» ----------
  const togetherConfig = useTogetherConfig()
  // a session opened from this player (the page's own join, if it has one, comes with the `together` prop)
  const [started, setStarted] = useState<TogetherJoin | null>(null)
  const [leftSession, setLeftSession] = useState(false)
  const joinNow = leftSession ? null : (started ?? together?.join ?? null)
  // the capsule's row of reactions is open (what the session says moves below it, and the controls stay)
  const [reacting, setReacting] = useState(false)
  const onReacting = useCallback((open: boolean) => {
    setReacting(open)
    setMenuOpen(open)
  }, [])
  const [note, setNote] = useState<{ key: number; text: string } | null>(null)
  const noteSeq = useRef(0)
  const say = (text: string) => setNote({ key: ++noteSeq.current, text })
  useEffect(() => {
    if (!note) return
    const id = window.setTimeout(() => setNote(null), 6000)
    return () => window.clearTimeout(id)
  }, [note])
  const tg = useTogether({
    join: joinNow,
    joinedAt: started ? undefined : together?.joinedAt,
    me: user ? { id: user.id, name: user.name } : null,
    onEnd: (why) => {
      setLeftSession(true)
      setStarted(null)
      together?.onSession?.(0)
      say(why === 'ended' ? t('wt.ended') : t('wt.left'))
    },
    port: {
      itemId,
      position: p.position,
      duration: () => p.durRef.current.reduce((a, b) => a + b, 0),
      paused: () => videoRef.current?.paused ?? true,
      // the first load (a join, the next episode's mount) is not a stall: the engine tells the two apart
      loading: () => !p.framed(),
      buffering: () => waitingNow,
      // the title played to its end (the last part's)
      ended: () => Boolean(videoRef.current?.ended) && p.part >= parts.length - 1,
      // stopped by something of the player's own: an error, a kid's time up, a tap awaited, the way out
      blocked: () => Boolean(p.error) || p.needsTap || Boolean(screenGuard.over) || leavingRef.current,
      play: () => void videoRef.current?.play().catch(() => undefined),
      pause: () => videoRef.current?.pause(),
      seek: (to) => p.seek(to, { quiet: true }),
      rate: () => videoRef.current?.playbackRate ?? 1,
      // the default speed too: a new source (a part, a restarted transcode) starts at it, not at 1
      setRate: (rate) => {
        const v = videoRef.current
        if (!v) return
        v.defaultPlaybackRate = rate
        v.playbackRate = rate
      },
      setGain: (g) => {
        gainRef.current = g
        applyVolume()
      },
      goToItem: (id) => together?.goToItem(id),
    },
  })
  togetherRef.current = tg
  // the session holds the film for somebody (the wait's card stands in the middle): the centre buttons give way to it,
  // and the timeline pops nothing up that could land on the card
  const holding = Boolean(tg.active && tg.view?.waiting)
  // a microphone that was not allowed: how to allow it, as often as it is refused
  const micHint = tg.view?.micHint ?? 0
  useEffect(() => {
    if (micHint > 0) say(t('wt.mic.hint'))
    // only a new refusal speaks
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [micHint])
  // a session of the address that could not be joined: the title plays alone, and says why (once)
  const joinNotice = together?.notice
  useEffect(() => {
    if (joinNotice) say(joinNotice)
    // only the notice that comes with the page speaks
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [joinNotice])
  // those already in the session (here, or asked and not answered yet) are not offered again
  const inSession = useMemo(() => tg.view?.members.filter((m) => m.status === 'joined' || m.status === 'invited').map((m) => m.id), [tg.view?.members])
  const showTogether = Boolean(together) && !stream && itemId > 0 && Boolean(togetherConfig?.available)
  const inviteMore = async (ids: number[]) => {
    if (joinNow) await inviteTogether(joinNow.session.id, ids)
    else {
      const j = await startTogether(itemId, ids)
      setStarted(j)
      setLeftSession(false)
      together?.onSession?.(j.session.id)
    }
    setTogetherSheet(null)
  }

  // ---------- full screen, PiP, AirPlay ----------
  const [fullscreen, setFullscreen] = useState(false)
  const canFullscreen = fullscreenSupported()
  const toggleFullscreen = useCallback(() => {
    const root = rootRef.current as WebkitElement | null
    if (fullscreenElement()) {
      if (document.exitFullscreen) void document.exitFullscreen().catch(() => {})
      else doc().webkitExitFullscreen?.()
    } else if (root?.requestFullscreen) void root.requestFullscreen().catch(() => {})
    else root?.webkitRequestFullscreen?.()
  }, [])
  useEffect(() => {
    const on = () => setFullscreen(Boolean(fullscreenElement()))
    document.addEventListener('fullscreenchange', on)
    document.addEventListener('webkitfullscreenchange', on)
    return () => {
      document.removeEventListener('fullscreenchange', on)
      document.removeEventListener('webkitfullscreenchange', on)
    }
  }, [])

  const [pipSupported, setPipSupported] = useState(false)
  useEffect(() => {
    const v = videoRef.current as WebkitVideo | null
    if (!v) return
    setPipSupported(Boolean(document.pictureInPictureEnabled || v.webkitSupportsPresentationMode?.('picture-in-picture')))
  }, [])
  // AirPlay (Safari): the button while a receiver is around; on one, the
  // session is reloaded with a media key (usePlayback.setRemote).
  const [airplayAvailable, setAirplayAvailable] = useState(false)
  const [wireless, setWireless] = useState(false)
  const { setRemote } = p
  useEffect(() => {
    const v = videoRef.current as WirelessVideo | null
    if (!v || !airplaySupported()) return
    const onAvailability = (e: Event) => setAirplayAvailable((e as Event & { availability?: string }).availability === 'available')
    const onTarget = () => {
      const on = Boolean(v.webkitCurrentPlaybackTargetIsWireless)
      setWireless(on)
      setRemote(on)
    }
    v.addEventListener('webkitplaybacktargetavailabilitychanged', onAvailability)
    v.addEventListener('webkitcurrentplaybacktargetiswirelesschanged', onTarget)
    return () => {
      v.removeEventListener('webkitplaybacktargetavailabilitychanged', onAvailability)
      v.removeEventListener('webkitcurrentplaybacktargetiswirelesschanged', onTarget)
    }
  }, [setRemote])
  const showAirplayPicker = () => (videoRef.current as WirelessVideo | null)?.webkitShowPlaybackTargetPicker?.()

  const togglePip = () => {
    const v = videoRef.current as WebkitVideo | null
    if (!v) return
    if (document.pictureInPictureElement) void document.exitPictureInPicture().catch(() => {})
    else if (v.requestPictureInPicture) void v.requestPictureInPicture().catch(() => {})
    else v.webkitSetPresentationMode?.('picture-in-picture')
  }

  // ---------- tracks ----------
  const [subIndex, setSubIndex] = useState(-1)
  // «Найти субтитры…» (admin, library files): a downloaded subtitle joins
  // the list of this part until the next session brings the server's list.
  const fileId = parts[p.part]?.id ?? 0
  const canFindSubs = Boolean(user?.isAdmin) && itemId > 0 && fileId > 0
  const [subsOverride, setSubsOverride] = useState<{ fileId: number; subs: SubTrack[] } | null>(null)
  useEffect(() => setSubsOverride(null), [p.subs])
  const subs = subsOverride && subsOverride.fileId === fileId ? subsOverride.subs : p.subs
  // scrub previews of a library file (a film in parts: its timeline spans
  // several files, so none)
  const preview = useTrickplay(!stream && itemId > 0 && parts.length === 1 ? fileId : undefined)
  const [cues, setCues] = useState<Cue[]>([])
  useEffect(() => {
    if (tracks) return
    const ac = new AbortController()
    getPlaybackPrefs(undefined, ac.signal).then((x) => setPrefs(asPrefs(x) ?? NO_PREFS), () => {})
    return () => ac.abort()
  }, [tracks])
  const chosen = useRef<Chosen>({})
  const remember = (choice: Parameters<typeof queueRemember>[1]) => {
    if (itemId > 0) queueRemember(itemId, choice)
  }
  // The subtitles of each part (and after an audio change): what was chosen
  // here, in the series, on this device, or the profile's defaults.
  const playingAudio = p.audio.find((a) => a.index === p.audioIndex)
  if (playingAudio) lastAudio.current = choiceOf(playingAudio)
  useEffect(() => {
    const c = chosen.current.sub
    const series = tracks?.series
    setSubIndex(
      pickSubtitle(p.subs, playingAudio, {
        series: c === 'off' ? undefined : (c ?? series?.subtitle),
        seriesOff: c === 'off' || (c === undefined && Boolean(series?.subtitlesOff)),
        prefs,
        device: pref(PREF.sub),
      }),
    )
    // playingAudio by its index: a new array of the same tracks changes nothing
  }, [p.subs, p.audioIndex, prefs, tracks])
  // Fetched once per URL (a session reload keeps the same tracks). An
  // embedded track takes the server minutes to extract: 503 = ask again; an
  // answer marked partial holds the cues extracted so far, and it is asked
  // again until it is whole.
  const subUrl = subs.find((x) => x.index === subIndex)?.url
  useEffect(() => {
    if (!subUrl) {
      setCues([])
      return
    }
    const ac = new AbortController()
    void followSubtitles(subUrl, ac.signal, setCues)
    return () => ac.abort()
  }, [subUrl])
  // «Субтитры раньше / позже» of this part's file, kept for the profile (library files)
  const [offsetMs, moveOffset] = useSubtitleOffset(fileId, tracks?.offsets[String(fileId)] ?? 0, itemId > 0 && fileId > 0 ? setSubtitleOffset : undefined)
  const shownCues = useMemo(() => activeCues(cues, offsetCueTime(p.localTime, offsetMs)), [cues, p.localTime, offsetMs])

  const chooseAudio = (index: number) => {
    const tr = p.audio.find((a) => a.index === index)
    if (tr) {
      setPref(PREF.audio, langKey(tr.lang))
      chosen.current.audio = choiceOf(tr)
      remember({ audio: choiceOf(tr) })
    }
    p.chooseAudio(index)
  }
  const chooseSub = (index: number) => {
    const s = subs.find((x) => x.index === index)
    setPref(PREF.sub, s ? langKey(s.lang) : '')
    chosen.current.sub = s ? choiceOf(s) : 'off'
    remember(s ? { subtitle: choiceOf(s) } : { subtitleOff: true })
    setSubIndex(index)
  }
  /**
   * After a download: reload the file's tracks and turn the new one on; the
   * sheet closes only then (a failure keeps it open with the message).
   */
  const subtitleDownloaded = async (lang: SubtitleLang) => {
    const forFile = fileId
    let fresh: SubTrack[]
    try {
      const it = await getItem(itemId)
      fresh = it.files.find((f) => f.id === forFile)?.subs ?? []
    } catch {
      throw new Error(tracksNotRefreshed())
    }
    const known = new Set(subs.map((x) => `${x.url}|${x.lang}|${x.title}`))
    const added =
      fresh.find((x) => x.external && x.url && x.lang === lang && !known.has(`${x.url}|${x.lang}|${x.title}`)) ??
      [...fresh].reverse().find((x) => x.external && x.url && x.lang === lang)
    if (!added) throw new Error(tracksNotRefreshed())
    setSubsOverride({ fileId: forFile, subs: fresh })
    setPref(PREF.sub, langKey(added.lang))
    chosen.current.sub = choiceOf(added)
    remember({ subtitle: choiceOf(added) })
    setSubIndex(added.index)
    setFindingSubs(false)
  }

  // ---------- skip segments: recap, intro, credits ----------
  const segs = useMemo(() => usableSegments(p.segments), [p.segments])
  const lastPart = p.part === parts.length - 1
  // «Смотреть титры»: until the next part (a new episode remounts the player)
  const [creditsDismissed, setCreditsDismissed] = useState(false)
  useEffect(() => setCreditsDismissed(false), [p.part])
  const inCredits = segmentAt(segs, p.localTime)?.kind === 'credits'
  const nextPillShown = Boolean(next) && lastPart && inCredits && !creditsDismissed
  const skipAction = useRef<(() => void) | null>(null)
  // «Пропускать сам» is the profile's (the server keeps it for every device)
  const [autoSkip, changeAutoSkip] = useAutoSkip(prefs, setPrefs)
  const playNext = () => {
    if (!next) return
    leavingRef.current = true
    videoRef.current?.pause()
    return playNextEpisode(true)
  }

  usePlayerKeys({
    toggle: p.toggle,
    skip: skipBy,
    volume: (d) => changeVolume((muted ? 0 : volume) + d),
    fullscreen: () => canFullscreen && toggleFullscreen(),
    mute: toggleMute,
    close: () => void close(),
    poke,
    segment: () => {
      const a = skipAction.current
      if (!a) return false
      a()
      return true
    },
    // stopped by «Экранное время»: no key plays on
    suspended: findingSubs || trackSheetOpen || suspendKeys || Boolean(screenGuard.over) || togetherSheet !== null,
  })

  // System media controls (lock screen, keyboard media keys).
  const { skip, toggle } = p
  useEffect(() => {
    // Music hands the system controls over first, so its clean-up can never
    // run after (and wipe) the video's registration below.
    audio.yieldSession()
    if (!('mediaSession' in navigator)) return
    const art = imageUrl(artwork)
    try {
      navigator.mediaSession.metadata = new MediaMetadata({ title, artist: subtitle ?? '', artwork: art ? [{ src: art }] : [] })
      navigator.mediaSession.setActionHandler('seekbackward', () => skip(-SKIP))
      navigator.mediaSession.setActionHandler('seekforward', () => skip(SKIP))
      // media keys, a headset, the lock screen: through the player's own play and pause (the browser's default acts on the
      // element alone, and a watched-together session would fight it)
      navigator.mediaSession.setActionHandler('play', () => {
        if (videoRef.current?.paused) toggle()
      })
      navigator.mediaSession.setActionHandler('pause', () => {
        if (videoRef.current && !videoRef.current.paused) toggle()
      })
    } catch {
      /* unsupported action */
    }
    return () => {
      try {
        navigator.mediaSession.metadata = null
        navigator.mediaSession.setActionHandler('seekbackward', null)
        navigator.mediaSession.setActionHandler('seekforward', null)
        navigator.mediaSession.setActionHandler('play', null)
        navigator.mediaSession.setActionHandler('pause', null)
      } catch {
        /* ignore */
      }
    }
  }, [artwork, skip, subtitle, title, toggle])

  const remaining = p.total - p.time
  // the card waits while «Следующая серия» shows at the credits; after
  // «Смотреть титры» or in a scene after the credits it is back (the end
  // of the file still plays the next episode)
  const showUpNext = Boolean(next) && !nextPillShown && !upNextDismissed && p.total > 0 && remaining <= UP_NEXT_SEC && remaining > 0 && !p.error

  return (
    <div
      ref={rootRef}
      className={[styles.root, shown ? styles.shown : styles.hidden].join(' ')}
      data-testid="player"
      // menus open inside the player: it stands above the page (ui/floating.ts)
      data-portal-host
      data-mode={p.mode || undefined}
      data-part={p.part + 1}
      // the capsule hangs at the top centre: the title ends before it (VideoPlayer.module.css)
      data-together={tg.active || undefined}
      onPointerMove={(e) => e.pointerType === 'mouse' && poke()}
      onPointerDown={poke}
      role="region"
      aria-label={t('player.video.aria', { title })}
    >
      <video
        ref={videoRef}
        className={styles.video}
        playsInline
        x-webkit-airplay="allow"
        preload="auto"
        {...p.mediaProps}
        onPause={() => {
          p.mediaProps.onPause()
          if (!closing.current) void save()
        }}
      />

      {/* Click plays/pauses with a mouse; a tap on a touch screen shows or hides the controls. */}
      <div
        className={styles.surface}
        aria-hidden
        onPointerDown={(e) => {
          pointerType.current = e.pointerType
        }}
        onClick={() => {
          if (pointerType.current === 'touch') {
            if (shown && p.playing) setVisible(false)
            else poke()
          } else p.toggle()
        }}
        onDoubleClick={() => canFullscreen && toggleFullscreen()}
      />

      <div className={styles.topScrim} aria-hidden />
      <div className={styles.bottomScrim} aria-hidden />

      {shownCues.length > 0 && (
        <div className={styles.subtitles} aria-live="off" data-size={prefs.subSize} data-bg={prefs.subBackground}>
          {shownCues.map((c, i) => (
            <p key={`${c.start}-${i}`}>
              <span className={look.cue}>{c.text}</span>
            </p>
          ))}
        </div>
      )}

      <header className={styles.top}>
        <IconButton
          icon={<Icon name="close" size={22} strokeWidth={2.2} />}
          label={t('player.video.close')}
          tooltip={t('player.video.closeHint')}
          material="glass"
          onClick={() => void close()}
        />
        <div className={styles.heading}>
          <h1 className={styles.title}>{title}</h1>
          {subtitle && <p className={styles.subtitle}>{subtitle}</p>}
        </div>
        {topActions && <div className={styles.topActions}>{topActions}</div>}
      </header>

      {tg.active && tg.view && (
        <>
          <TogetherCapsule
            people={tg.view.members.filter((m) => m.status === 'joined').sort((a, b) => Number(b.id === user?.id) - Number(a.id === user?.id))}
            speaking={tg.view.speaking}
            link={tg.view.link}
            micOn={tg.view.micOn}
            micDenied={tg.view.micDenied}
            hidden={!shown}
            balance={tg.balance}
            onBalance={tg.setBalance}
            onMic={tg.toggleMic}
            onReact={tg.react}
            onLeave={tg.leave}
            onOpenChange={onReacting}
          />
          <TogetherOverlay view={tg.view} people={tg.view.members} chromeShown={shown} pickerOpen={reacting} onStartWithout={tg.startWithout} />
          <Reactions reactions={tg.view.reactions} />
        </>
      )}

      {/* waiting for a tap to start: «Смотреть» below is the only control, not a second play button; waiting for the
          others to come: the wait's card stands there instead (the film is held, a play button would do nothing) */}
      <div className={styles.center} hidden={(p.needsTap && !p.error) || holding}>
        <button type="button" className={`${styles.skip} glass-clear`} onClick={() => skipBy(-SKIP)} aria-label={t('player.video.back10')} title={t('player.video.back10Hint')}>
          <Icon name="back10" size={36} strokeWidth={1.9} />
        </button>
        <button
          type="button"
          className={`${styles.bigPlay} glass-clear`}
          onClick={p.toggle}
          aria-label={p.playing ? t('common.pause') : t('common.watch')}
          title={p.playing ? t('player.video.pauseHint') : t('player.video.playHint')}
          disabled={Boolean(p.error)}
        >
          {p.waiting && !p.needsTap && !p.error ? (
            <span className={styles.waiting} role="status" aria-label={t('common.loading')}>
              <Spinner track className={styles.spinner} />
            </span>
          ) : (
            <Icon name={p.playing ? 'pause' : 'play'} size={44} />
          )}
        </button>
        <button type="button" className={`${styles.skip} glass-clear`} onClick={() => skipBy(SKIP)} aria-label={t('player.video.forward10')} title={t('player.video.forward10Hint')}>
          <Icon name="forward10" size={36} strokeWidth={1.9} />
        </button>
      </div>

      {wireless && (p.keyFailed || subIndex >= 0) && (
        <div className={`${styles.airplayNote} glass`} role="status">
          {p.keyFailed ? t('player.video.airplayNoAccess') : t('player.video.airplayNoSubtitles')}
        </div>
      )}

      {(p.refreshing || waitingNote) && p.waiting && !p.needsTap && !p.error && (
        <div className={`${styles.waitNote} glass`}>{p.refreshing ? t('player.video.refreshing') : waitingNote}</div>
      )}

      <footer className={styles.bottom}>
        <div className={styles.scrubBox}>
          <Scrubber
            time={p.time}
            duration={p.total}
            buffered={p.buffered}
            onSeek={seek}
            onScrubbing={setScrubbing}
            marks={places.length > 0 && <FamilyMarks places={places} total={p.total} onJump={jumpToPlace} />}
            preview={preview}
            quiet={holding}
          />
          {ret.back && <ReturnPill className={styles.returnPill} label={ret.back.label} onReturn={returnBack} onDismiss={ret.clear} />}
        </div>
        <div className={styles.tools}>
          <div className={styles.toolsLeft}>
            <VolumeControl
              volume={volume}
              muted={muted}
              onVolume={changeVolume}
              onToggleMute={toggleMute}
              muteLabel={t('player.video.mute')}
              unmuteLabel={t('player.video.unmute')}
              title={t('player.video.soundHint')}
            />
            {parts.length > 1 && (
              <span className={styles.partLabel}>
                {t('player.video.part', { n: p.part + 1, total: parts.length })}
              </span>
            )}
          </div>
          <div className={styles.toolsRight}>
            {stream ? (
              p.streamQuality && (
                <StreamQualityMenu
                  info={p.streamQuality}
                  onChange={(q) => {
                    stream.onQuality?.(q)
                    p.chooseStreamQuality(q)
                  }}
                  onOpenChange={setMenuOpen}
                />
              )
            ) : (
              <QualityMenu
                quality={p.quality}
                info={p.qualityInfo}
                onChange={(q) => {
                  saveQuality(q)
                  p.chooseQuality(q)
                }}
                onOpenChange={setMenuOpen}
              />
            )}
            <SkipMenu
              kinds={{ recap: segs.some((s) => s.kind === 'recap'), intro: segs.some((s) => s.kind === 'intro'), credits: segs.some((s) => s.kind === 'credits') }}
              value={autoSkip}
              onChange={changeAutoSkip}
              onOpenChange={setMenuOpen}
            />
            <TrackMenu
              audio={p.audio}
              audioIndex={p.audioIndex}
              subtitles={subs}
              subIndex={subIndex}
              onAudio={chooseAudio}
              onSubtitle={chooseSub}
              onOpenChange={setMenuOpen}
              onFindSubtitles={canFindSubs ? () => setFindingSubs(true) : undefined}
              actions={trackActions.rows}
              subOffsetMs={offsetMs}
              onSubOffset={(ms) => moveOffset(clampSubtitleOffset(ms))}
            />
            {airplayAvailable && (
              <IconButton
                icon="airplay"
                label="AirPlay"
                size="sm"
                material="clear"
                className={styles.airplay}
                onClick={showAirplayPicker}
                aria-pressed={wireless}
                data-active={wireless || undefined}
              />
            )}
            {showTogether && (
              <IconButton
                icon="together"
                label={t('wt.button')}
                size="sm"
                material="clear"
                onClick={() => {
                  setInviteAt(p.time)
                  setTogetherSheet('invite')
                }}
              />
            )}
            {sendTo && (
              <SendToTV
                what={sendTo}
                // the profile's own place (not the one held during a family jump)
                position={() => heldPosition(holdRef.current, p.absRef.current).pos}
                onSent={() => videoRef.current?.pause()}
                onMenuOpenChange={setMenuOpen}
              />
            )}
            {pipSupported && (
              <IconButton icon="pip" label={t('player.video.pip')} size="sm" material="clear" onClick={togglePip} />
            )}
            {canFullscreen && (
              <IconButton
                icon={fullscreen ? 'collapse' : 'expand'}
                label={fullscreen ? t('player.video.exitFullScreen') : t('player.video.fullScreen')}
                tooltip={t('player.video.fullScreenHint')}
                size="sm"
                material="clear"
                onClick={toggleFullscreen}
              />
            )}
          </div>
        </div>
      </footer>

      {!p.error && segs.length > 0 && (
        <SkipControls
          segments={segs}
          part={p.part}
          time={p.localTime}
          durationSec={p.durRef.current[p.part] ?? 0}
          playing={p.playing}
          controlsShown={shown}
          hasNext={Boolean(next) && lastPart}
          creditsDismissed={creditsDismissed}
          onDismissCredits={() => setCreditsDismissed(true)}
          autoSkip={autoSkip}
          onSeek={(sec) => {
            ret.clear()
            p.seekPart(sec)
          }}
          onNext={playNext}
          onEnd={() => (lastPart ? finishRef.current() : p.seekPart(p.durRef.current[p.part] ?? 0))}
          actionRef={skipAction}
        />
      )}

      {showUpNext && next && (
        <aside className={`${styles.upNext} glass-strong`} aria-label={t('player.video.upNext')}>
          {next.image && <img src={imageUrl(next.image, 480)} alt="" className={styles.upNextArt} />}
          <div className={styles.upNextText}>
            <span className={styles.upNextEyebrow}>{t('player.video.upNextCode', { code: next.code })}</span>
            <span className={styles.upNextTitle}>{next.title}</span>
            <div className={styles.upNextActions}>
              <Button size="small" icon="play" onClick={() => void playNextEpisode(false)}>
                {t('common.watch')}
              </Button>
              <Button size="small" variant="secondary" onClick={() => setUpNextDismissed(true)}>
                {t('player.video.hide')}
              </Button>
            </div>
          </div>
        </aside>
      )}

      {p.needsTap && !p.error && (
        <button type="button" className={styles.tapToPlay} onClick={p.toggle}>
          <Icon name="play" size={30} />
          <span>{t('common.watch')}</span>
        </button>
      )}

      {screenGuard.warnMinutes !== null && !screenGuard.over && (
        <div className={`${styles.screenToast} glass-strong`} role="status">
          <Icon name="clock" size={18} />
          <span>{t('player.screen.warn', { count: screenGuard.warnMinutes })}</span>
        </div>
      )}

      {screenGuard.over && (
        <div className={styles.errorWrap}>
          <div className={`${styles.error} ${styles.screenOver} glass-strong`} role="alert">
            <Icon name="moon" size={36} strokeWidth={1.6} />
            <h2>{t('player.screen.overTitle')}</h2>
            <p>{screenGuard.over}</p>
            <div className={styles.errorActions}>
              <Button onClick={() => void close()}>{t('common.close')}</Button>
            </div>
          </div>
        </div>
      )}

      {p.error && !screenGuard.over && (
        <div className={styles.errorWrap}>
          <div className={`${styles.error} glass-strong`} role="alert">
            <Icon name="warning" size={36} strokeWidth={1.6} />
            <h2>{t('player.video.playFailed')}</h2>
            <p>{p.error}</p>
            {stream ? (
              <div className={styles.errorActions}>
                <Button onClick={stream.onOtherSource}>{t('player.video.otherSource')}</Button>
                {p.streamQuality && otherQuality(p.streamQuality.options, p.streamQuality.current) && (
                  <Button
                    variant="secondary"
                    onClick={() => {
                      const q = otherQuality(p.streamQuality!.options, p.streamQuality!.current)
                      stream.onQuality?.(q)
                      p.chooseStreamQuality(q)
                    }}
                  >
                    {t('player.video.otherQuality')}
                  </Button>
                )}
              </div>
            ) : (
              <div className={styles.errorActions}>
                <Button onClick={p.retry}>{t('common.retry')}</Button>
                <Button variant="secondary" onClick={() => void close()}>
                  {t('common.close')}
                </Button>
              </div>
            )}
          </div>
        </div>
      )}

      {findingSubs && canFindSubs && (
        <SubtitleSearchSheet
          fileId={fileId}
          container={rootRef.current}
          onClose={() => setFindingSubs(false)}
          onDownloaded={subtitleDownloaded}
        />
      )}
      {togetherSheet === 'invite' && (
        <InviteSheet itemId={itemId} itemLine={together?.line} position={inviteAt} container={rootRef.current} exclude={inSession} onInvite={inviteMore} onClose={() => setTogetherSheet(null)} />
      )}
      {note && (
        <Toast container={rootRef.current} messageKey={note.key} className={styles.togetherToast}>
          {note.text}
        </Toast>
      )}
      {/* an addon's sheet over the player: mounted in it, so it shows in full screen */}
      <SheetContainer.Provider value={rootRef.current}>{trackActions.node}</SheetContainer.Provider>
      {overlay?.(rootRef.current, () => heldPosition(holdRef.current, p.absRef.current).pos)}
    </div>
  )
}
