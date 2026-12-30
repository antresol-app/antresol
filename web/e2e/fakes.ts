// Fake outside world for the metadata and import tests: a TMDB API that
// knows two movies and two aired series, an OPDS catalog with one book,
// MusicBrainz (+ Cover Art Archive) that knows three albums, Open Library
// (+ covers) that knows three books. A build's own e2e adds routes
// (startFakes(routes), vault.ts fakesExtension).
import { readFileSync } from 'node:fs'
import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

/** Closes a fake server with every connection to it: one the other side opened and sent nothing on keeps a plain
 *  close() waiting on Node 22 and 24, for longer than a test may run. */
export const closeServer = (server: Server) =>
  new Promise<void>((done) => {
    server.close(() => done())
    server.closeAllConnections()
  })

const IMAGES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'images')

export const FAKE_MOVIE = {
  id: 4242,
  title: 'Тестовый фильм',
  original: 'Test Movie',
  year: 2024,
}
/** A second TMDB movie, found by «второй» or «second» (a title of its own beside FAKE_MOVIE). */
export const FAKE_MOVIE_2 = {
  id: 4245,
  title: 'Второй тестовый фильм',
  original: 'Second Test Movie',
  year: 2023,
}
const FAKE_MOVIES = [FAKE_MOVIE, FAKE_MOVIE_2]
/**
 * A rated (6+) movie the library lacks, found by «мульт» or «cartoon»: a kid
 * profile may ask for it (kid-requests.spec).
 */
export const FAKE_KIDS_MOVIE = {
  id: 4250,
  title: 'Детский мультфильм',
  original: 'Kids Cartoon',
  year: 2022,
}
/** A TMDB series whose first season has aired. */
export const FAKE_SERIES = {
  id: 4343,
  title: 'Тестовый сериал',
  original: 'Test Show',
  year: 2023,
  episodes: 3,
}
/** A second aired series (two series taken over by «Переезд»). */
export const FAKE_SERIES_2 = {
  id: 4344,
  title: 'Второй тестовый сериал',
  original: 'Second Test Show',
  year: 2022,
  episodes: 2,
}
const FAKE_TV = [FAKE_SERIES, FAKE_SERIES_2]
/**
 * A public Goodreads profile's shelf widget (/goodreads/review/custom_widget/<id>):
 * the books of the e2e library (books-media.ts) and one the library lacks.
 */
export const FAKE_GOODREADS = {
  profile: 12345,
  shelves: {
    read: [
      { title: 'Пробная книга (Классика, #1)', author: 'Иван Тестов' },
      { title: 'Книга, которой нет в библиотеке', author: 'Некто Безымянный' },
    ],
    'currently-reading': [] as { title: string; author: string }[],
    'to-read': [{ title: 'Война и мир', author: 'Лев Толстой' }],
  } as Record<string, { title: string; author: string }[]>,
}

/** The widget script Goodreads serves: the list's HTML as one JavaScript string. */
function goodreadsWidget(id: string, books: { title: string; author: string }[]): string {
  const html = [
    `<div class="gr_custom_container_${id}"><h2 class="gr_custom_header_${id}"><a rel="nofollow" href="https://www.goodreads.com/">Читатель&#39;s books</a></h2>`,
    ...books.map(
      (b) =>
        `<div class="gr_custom_each_container_${id}"><div class="gr_custom_title_${id}"><a rel="nofollow" href="https://www.goodreads.com/review/show/1">${b.title}</a></div>` +
        `<div class="gr_custom_author_${id}">by <a rel="nofollow" href="https://www.goodreads.com/author/show/1.A">${b.author}</a></div></div>`,
    ),
    '</div>',
  ].join('\n')
  const esc = html.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/'/g, "\\'").replace(/\//g, '\\/').replace(/\n/g, '\\n')
  return `  var widget_code = '${esc}'\n  var widget_div = document.getElementById('gr_custom_widget_${id}')\n`
}

/** An OPDS catalog at /opds. */
export const FAKE_OPDS = { path: '/opds', title: 'Тестовая библиотека' }

/** MusicBrainz release groups (found by «кино»); the first one has a release on the fake site. */
export const FAKE_ALBUMS = [
  {
    id: '0b2a4c1e-1111-4000-8000-000000000001',
    title: 'Группа крови',
    artist: 'Кино',
    year: 1988,
    image: 'elections-poster.jpg',
  },
  {
    id: '0b2a4c1e-1111-4000-8000-000000000002',
    title: 'Звезда по имени Солнце',
    artist: 'Кино',
    year: 1989,
    image: 'garlic-poster.jpg',
  },
  {
    id: '0b2a4c1e-1111-4000-8000-000000000003',
    title: 'Кино (Чёрный альбом)',
    artist: 'Кино',
    year: 1990,
    image: 'wolf-poster.jpg',
  },
]

/** Open Library works (found by «мастер» or «булгаков»). */
export const FAKE_BOOKS = [
  {
    key: '/works/OL1000001W',
    title: 'Мастер и Маргарита',
    author: 'Михаил Булгаков',
    year: 1967,
    cover: 101,
    image: 'catchme-poster.jpg',
  },
  {
    key: '/works/OL1000002W',
    title: 'Собачье сердце',
    author: 'Михаил Булгаков',
    year: 1987,
    cover: 102,
    image: 'drain-poster.jpg',
  },
  {
    key: '/works/OL1000003W',
    title: 'Белая гвардия',
    author: 'Михаил Булгаков',
    year: 1925,
    cover: 0,
    image: '',
  },
]

export interface Fakes {
  url: string
  close: () => Promise<void>
}

/**
 * More routes of the fake outside world (a build's own e2e adds them):
 * true when the route answered the request.
 */
export type FakeRoutes = (req: IncomingMessage, res: ServerResponse, u: URL) => boolean

export async function startFakes(routes?: FakeRoutes): Promise<Fakes> {
  const image = (res: ServerResponse, name: string) => {
    res.writeHead(200, { 'Content-Type': 'image/jpeg' })
    res.end(readFileSync(path.join(IMAGES, name)))
  }
  const server: Server = createServer((req, res) => {
    const u = new URL(req.url ?? '/', 'http://x')
    const json = (v: unknown) => {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify(v))
    }
    const p = u.pathname
    const widget = /^\/goodreads\/review\/custom_widget\/(\d+)$/.exec(p)
    if (widget) {
      if (Number(widget[1]) !== FAKE_GOODREADS.profile) {
        res.writeHead(200, { 'Content-Type': 'text/javascript' })
        return res.end(`  var widget_code = '  This Goodreads widget is not correct.  '\n`)
      }
      res.writeHead(200, { 'Content-Type': 'text/javascript' })
      return res.end(goodreadsWidget(u.searchParams.get('widget_id') ?? 'x', FAKE_GOODREADS.shelves[u.searchParams.get('shelf') ?? ''] ?? []))
    }
    if (p === '/3/search/movie') {
      const q = (u.searchParams.get('query') ?? '').toLowerCase()
      const second = q.includes('втор') || q.includes('second')
      const kids = q.includes('мульт') || q.includes('cartoon')
      const hits = second ? [FAKE_MOVIE_2] : kids ? [FAKE_KIDS_MOVIE] : q.includes('тест') || q.includes('test') ? [FAKE_MOVIE] : []
      return json({
        results: hits.map((m) => ({
          id: m.id,
          title: m.title,
          original_title: m.original,
          release_date: `${m.year}-03-01`,
          overview: 'Фильм для проверки поиска.',
          poster_path: '',
        })),
      })
    }
    if (p === '/3/search/tv') return json({ results: [] })
    const tv = /^\/3\/tv\/(\d+)(\/season\/1)?$/.exec(p)
    const show = tv ? FAKE_TV.find((x) => x.id === Number(tv[1])) : undefined
    if (show && !tv![2]) {
      return json({
        id: show.id,
        name: show.title,
        original_name: show.original,
        first_air_date: `${show.year}-02-01`,
        overview: 'Сериал для проверки слежения.',
        genres: [{ name: 'Драма' }],
        episode_run_time: [45],
        seasons: [{ season_number: 1, episode_count: show.episodes }],
        // rated: a kid profile may ask for it
        content_ratings: { results: [{ iso_3166_1: 'RU', rating: '6+' }] },
      })
    }
    if (show) {
      // aired long ago: every episode is due
      return json({
        season_number: 1,
        air_date: `${show.year}-02-01`,
        episodes: Array.from({ length: show.episodes }, (_, i) => ({
          episode_number: i + 1,
          name: `Серия ${i + 1}`,
          overview: '',
          still_path: null,
          air_date: `${show.year}-02-${String(1 + i * 7).padStart(2, '0')}`,
        })),
      })
    }
    const kidsFilm = /^\/3\/movie\/(\d+)(\/release_dates)?$/.exec(p)
    if (kidsFilm && Number(kidsFilm[1]) === FAKE_KIDS_MOVIE.id) {
      const rated = { results: [{ iso_3166_1: 'RU', release_dates: [{ certification: '6' }] }] }
      if (kidsFilm[2]) return json(rated)
      return json({
        id: FAKE_KIDS_MOVIE.id,
        title: FAKE_KIDS_MOVIE.title,
        original_title: FAKE_KIDS_MOVIE.original,
        release_date: `${FAKE_KIDS_MOVIE.year}-03-01`,
        overview: 'Мультфильм для проверки просьб детей.',
        genres: [{ name: 'Мультфильм' }],
        runtime: 80,
        release_dates: rated,
      })
    }
    const movie = /^\/3\/movie\/(\d+)$/.exec(p)
    const film = movie ? FAKE_MOVIES.find((m) => m.id === Number(movie[1])) : undefined
    if (film) {
      return json({
        id: film.id,
        title: film.title,
        original_title: film.original,
        release_date: `${film.year}-03-01`,
        overview: 'Фильм для проверки поиска.',
        genres: [{ name: 'Драма' }],
        runtime: 101,
      })
    }
    if (p.startsWith('/3/')) {
      res.writeHead(404, { 'Content-Type': 'application/json' })
      return res.end('{"status_code":34}')
    }
    // MusicBrainz: a free-text release group search (the library's own lookups find nothing)
    if (p === '/ws/2/release-group') {
      const q = (u.searchParams.get('query') ?? '').toLowerCase()
      const hit = !q.includes('releasegroup:') && (q.includes('кино') || q.includes('крови'))
      return json({
        'release-groups': hit
          ? FAKE_ALBUMS.map((a) => ({
              id: a.id,
              title: a.title,
              score: 100,
              'first-release-date': `${a.year}-01-05`,
              'artist-credit': [
                {
                  name: a.artist,
                  joinphrase: '',
                  artist: { id: 'artist-kino', name: a.artist },
                },
              ],
            }))
          : [],
      })
    }
    const caa = /^\/caa\/release-group\/([^/]+)\/front-500$/.exec(p)
    if (caa) {
      const a = FAKE_ALBUMS.find((x) => x.id === caa[1])
      if (a) return image(res, a.image)
    }
    // Open Library: a free-text search (q); title/author lookups of the library find nothing
    if (p === '/ol/search.json') {
      const q = (u.searchParams.get('q') ?? '').toLowerCase()
      const hit = q.includes('мастер') || q.includes('булгаков')
      return json({
        docs: hit
          ? FAKE_BOOKS.map((b) => ({
              key: b.key,
              title: b.title,
              author_name: [b.author],
              first_publish_year: b.year,
              cover_i: b.cover || undefined,
            }))
          : [],
      })
    }
    const olc = /^\/olc\/b\/id\/(\d+)-L\.jpg$/.exec(p)
    if (olc) {
      const b = FAKE_BOOKS.find((x) => x.cover === Number(olc[1]))
      if (b?.image) return image(res, b.image)
    }
    // OPDS 1.2: a root feed with an OpenSearch link, one book in search results
    const base = `http://${req.headers.host}`
    if (p === FAKE_OPDS.path) {
      res.writeHead(200, {
        'Content-Type': 'application/atom+xml;profile=opds-catalog;kind=navigation',
      })
      return res.end(`<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>urn:fake:opds</id>
  <title>${FAKE_OPDS.title}</title>
  <updated>2026-01-01T00:00:00Z</updated>
  <link rel="self" href="${base}/opds" type="application/atom+xml;profile=opds-catalog;kind=navigation"/>
  <link rel="start" href="${base}/opds" type="application/atom+xml;profile=opds-catalog;kind=navigation"/>
  <link rel="search" href="${base}/opds/opensearch.xml" type="application/opensearchdescription+xml"/>
  <entry>
    <id>urn:fake:new</id>
    <title>Новинки</title>
    <updated>2026-01-01T00:00:00Z</updated>
    <link rel="subsection" href="${base}/opds/search?q=" type="application/atom+xml;profile=opds-catalog;kind=acquisition"/>
  </entry>
</feed>`)
    }
    if (p === '/opds/opensearch.xml') {
      res.writeHead(200, {
        'Content-Type': 'application/opensearchdescription+xml',
      })
      return res.end(`<?xml version="1.0" encoding="utf-8"?>
<OpenSearchDescription xmlns="http://a9.com/-/spec/opensearch/1.1/">
  <ShortName>${FAKE_OPDS.title}</ShortName>
  <Url type="application/atom+xml;profile=opds-catalog;kind=acquisition" template="${base}/opds/search?q={searchTerms}"/>
</OpenSearchDescription>`)
    }
    if (p === '/opds/search') {
      res.writeHead(200, {
        'Content-Type': 'application/atom+xml;profile=opds-catalog;kind=acquisition',
      })
      const b = FAKE_BOOKS[0]!
      return res.end(`<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom" xmlns:dc="http://purl.org/dc/terms/">
  <id>urn:fake:search</id>
  <title>Поиск</title>
  <updated>2026-01-01T00:00:00Z</updated>
  <entry>
    <id>urn:fake:book:1</id>
    <title>${b.title}</title>
    <author><name>${b.author}</name></author>
    <dc:language>ru</dc:language>
    <updated>2026-01-01T00:00:00Z</updated>
    <link rel="http://opds-spec.org/acquisition" href="${base}/opds/book/1.epub" type="application/epub+zip"/>
  </entry>
</feed>`)
    }
    if (routes?.(req, res, u)) return
    res.writeHead(404)
    res.end()
  })
  await new Promise<void>((r) => server.listen(0, '127.0.0.1', r))
  const { port } = server.address() as AddressInfo
  return {
    url: `http://127.0.0.1:${port}`,
    close: () => closeServer(server),
  }
}

