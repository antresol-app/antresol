// Starts an episode's source through its addon's player. A player that says
// whether the source started (play's promise) lets a tap go on with the next
// source of the same kind and voice when one does not, and lets the guide
// remember only a pick that plays.
import { useCallback, useEffect, useRef, useState } from 'react'
import type { EpisodeSource, SourceKind, TitleEpisode } from '../../api/types'
import { playerCaps } from '../../state/offers'
import { nextSource } from '../../state/pickSource'
import type { EpisodePlay } from './episodeTypes'

/** How many sources one tap tries, and for how long it looks for another. */
const MAX_TRIES = 4
const TRY_FOR_MS = 20_000

export interface SourceStart {
  /**
   * Whether src, or for a tap one like it, started (true too when its player does not say). A tap that
   * started nothing goes to `none`, else shows src's failure; the player of one picked by hand shows it itself.
   */
  start: (ep: TitleEpisode, src: EpisodeSource, byHand: boolean, none?: () => void) => Promise<boolean>
  /** The episode being started. */
  starting: TitleEpisode | null
}

export function useSourceStart(playerFor: (kind: SourceKind) => EpisodePlay | null): SourceStart {
  const [starting, setStarting] = useState<TitleEpisode | null>(null)
  const players = useRef(playerFor)
  players.current = playerFor
  // a newer start, or leaving the page, ends the one before
  const turn = useRef(0)
  useEffect(
    () => () => {
      turn.current++
    },
    [],
  )
  const start = useCallback(async (ep: TitleEpisode, src: EpisodeSource, byHand: boolean, none?: () => void) => {
    const mine = ++turn.current
    const play = (s: EpisodeSource, hand: boolean) => players.current(s.kind)?.play(ep, s, { byHand: hand, caps: playerCaps() })
    setStarting(null)
    const first = play(src, byHand)
    if (!first) return true
    setStarting(ep)
    try {
      const tried: EpisodeSource[] = []
      const until = Date.now() + TRY_FOR_MS
      for (let s: EpisodeSource | null = src, going: void | Promise<void> = first; s; ) {
        try {
          await going
          return true
        } catch {
          if (byHand || mine !== turn.current) return false
        }
        tried.push(s)
        s = tried.length < MAX_TRIES && Date.now() < until ? nextSource(ep.sources, tried) : null
        if (s) going = play(s, false)
      }
      if (none) none()
      else await play(src, true)?.catch(() => undefined)
      return false
    } finally {
      if (mine === turn.current) setStarting(null)
    }
  }, [])
  return { start, starting }
}
