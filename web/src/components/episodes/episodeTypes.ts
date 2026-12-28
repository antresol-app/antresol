// The shapes the episode guide hands a player of non-library sources
// (an addon's `episodeActions` entry) and takes back.
import type { ReactNode } from 'react'
import type { ClientCaps, EpisodeSource, SourceChoice, SourceKind, TitleEpisode } from '../../api/types'

/** `choice`: the profile's source choice of the title (a source plays at its quality). */
export type EpisodeCtx = { kind: 'series' | 'movie'; tmdbId: number; title: string; poster?: string; episodes: TitleEpisode[]; choice?: SourceChoice | null }

/** An episode on its way to the library; `size` 0: not known yet. */
export type EpisodeDownload = { done: number; size: number; paused?: boolean }

/** `byHand`: the viewer picked this very source; `caps`: what the app's player can play. */
export type EpisodePlayHow = { byHand: boolean; caps: ClientCaps }

export interface EpisodePlay {
  /**
   * A promise says whether the source started. Rejected for a tap (`byHand` false), nothing was opened or
   * said and the app tries another source; for a pick by hand the player has shown the failure, and the
   * app does not remember the pick. No promise: it is taken to have started.
   */
  play(ep: TitleEpisode, src: EpisodeSource, how?: EpisodePlayHow): void | Promise<void>
  /** «Другие источники…»: the player's own way of finding another source of that episode. */
  other(ep: TitleEpisode): void
  /** «Скачать серию»: for sources that can be brought into the library. */
  download?(ep: TitleEpisode, src: EpisodeSource): void
  /** The kinds a tap prefers when the profile saved no choice for the title (pickSource's `prefer`). */
  prefer?: readonly SourceKind[]
  /** The episodes that download now, by `<season>:<number>`: their rows say so. A new object when it changes. */
  downloads?: Readonly<Record<string, EpisodeDownload>>
  /** The sheets and dialogs it renders. */
  node: ReactNode
}
