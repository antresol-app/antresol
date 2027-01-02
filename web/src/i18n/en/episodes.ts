// English strings (the episode guide: sources of an episode, the source picker).
import type { EnOf } from '../types'
import type ru from '../ru/episodes'

export default {
  'episodes.new': 'new',
  'episodes.downloading': 'Downloading {n}%',
  'episodes.paused': 'Paused {n}%',
  'episodes.progress': 'Resume at {time}',
  'episodes.upcoming': 'Airs {date}',
  'episodes.noSources': 'no sources',
  'episodes.choose': 'Choose a source',
  'episodes.view': 'View',
  'episodes.view.released': 'As released',
  'episodes.view.tmdb': 'As on TMDB',
  'episodes.tmdbSeason': 'Season {n} on TMDB',
  'episodes.kind.library': 'Disk',
  'episodes.sheet.title': 'Episode {n} · {name}',
  'episodes.sheet.otherLang': 'Other',
  'episodes.sheet.subs': 'Subtitles',
  'episodes.sheet.other': 'Other sources…',
  'episodes.sheet.download': 'Download episode',
  'episodes.sheet.toDevice': 'To this device',
} satisfies EnOf<typeof ru>
