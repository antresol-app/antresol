// The home page's motion: the scroll becomes --p (0 to 1) of each scene, the
// style sheet does the rest. Reduced motion gets the same pictures as cuts.
{
  const root = document.documentElement
  const still = matchMedia('(prefers-reduced-motion: reduce)')
  const scenes = [...document.querySelectorAll('.scene')]
  const stage = document.querySelector('.stage')
  const tour = document.querySelector('.tour')
  const chapters = [...document.querySelectorAll('.chapter')]
  const video = document.getElementById('reel')
  const pause = document.getElementById('pause')
  const clamp = (x) => Math.min(1, Math.max(0, x))
  // eased progress of p between two points
  const ease = (p, from, to) => { const x = clamp((p - from) / (to - from)); return x * x * (3 - 2 * x) }

  // The screens of the TV and of the phone, and what their buttons do. Both
  // know how far the film was watched: the phone goes on where the TV stopped.
  const films = {
    sintel: ['Sintel', 888, 141], caminandes: ['Caminandes', 150, 52], bunny: ['Big Buck Bunny', 596, 96],
    spring: ['Spring', 464, 0], tears: ['Tears of Steel', 734, 0], elephants: ['Elephants Dream', 654, 0],
  }
  const places = {}
  const clock = (s) => Math.floor(s / 60) + ':' + String(Math.floor(s % 60)).padStart(2, '0')
  // the song goes on by the clock on both players, without a sound
  const song = {
    at: 6, length: 215, timer: 0,
    draw() {
      document.querySelectorAll('.song').forEach((s) => {
        const [gone, left] = s.querySelectorAll('time')
        s.style.setProperty('--at', this.at / this.length)
        gone.textContent = clock(this.at); left.textContent = '-' + clock(this.length - this.at)
      })
      document.querySelectorAll('[data-do="song:toggle"]').forEach((b) => b.classList.toggle('paused', !this.timer))
    },
    stop() { clearInterval(this.timer); this.timer = 0; this.draw() },
    play() { if (!this.timer) this.timer = setInterval(() => { this.at = (this.at + 1) % this.length; this.draw() }, 1000); this.draw() },
    press(what) {
      if (what === 'toggle') return this.timer ? this.stop() : this.play()
      if (what === 'start') this.at = 0
      this.play()
    },
  }
  const device = (el) => {
    const views = Object.fromEntries([...el.querySelectorAll('.view')].map((v) => [v.dataset.view, v]))
    const player = views.player, clip = player.querySelector('video')
    const [gone, left] = player.querySelectorAll('time')
    const menus = [...el.querySelectorAll('[data-menu]')]
    let now = null, before = null, film = null, start = 0
    const menu = (name) => menus.forEach((m) => {
      const open = m.dataset.menu === name && !m.classList.contains('open')
      m.classList.toggle('open', open); m.inert = !open
    })
    const load = () => el.querySelectorAll('img[data-src]').forEach((i) => { i.src = i.dataset.src; i.removeAttribute('data-src') })
    const stop = () => { if (film) places[film] = start + clip.currentTime; clip.pause() }
    const show = (name) => {
      if (name !== 'film') load()
      if (now === 'player' && name !== 'player') { stop(); film = null }
      if (name === 'player' && now !== 'player') before = now
      if (now !== name && views[name]?.querySelector('.song')) song.play()
      now = name
      for (const v in views) { views[v].classList.toggle('on', v === name); views[v].inert = v !== name }
      el.classList.toggle('film', name === 'film')
      menu(null)
      menus.forEach((m) => m.querySelectorAll('[data-section], [data-order]').forEach((b) =>
        b.classList.toggle('here', b.dataset.order === name || (!!b.dataset.section && b.dataset.section === views[name]?.dataset.section))))
    }
    const play = (name, anew) => {
      for (const d of devices) if (d.el !== el) d.leave()
      const [title, length, at] = films[name]
      const place = anew ? 0 : places[name] ?? at
      film = null
      clip.src = document.getElementById('reel').src.replace('reel.mp4', 'play-' + name + '.mp4')
      const from = anew || places[name] === undefined ? 0 : (place - at + 1400) % 14
      start = place - from
      clip.onloadedmetadata = () => { clip.currentTime = from; film = name }
      clip.ontimeupdate = () => {
        const t = Math.max(0, start + clip.currentTime)
        gone.textContent = clock(t); left.textContent = '-' + clock(length - t)
        player.style.setProperty('--at', t / length)
      }
      player.querySelector('b').textContent = title
      player.classList.remove('paused')
      show('player')
      clip.play().catch(() => {})
    }
    const leave = () => { if (now === 'player') show(before) }
    el.addEventListener('click', (e) => {
      const b = e.target.closest('button')
      if (el.querySelector('.open') && !e.target.closest('.open')) return menu(null)
      if (!b) return
      el.closest('.stage').classList.add('used')
      if (b.classList.contains('whole')) { player.classList.toggle('paused', !clip.paused); clip.paused ? clip.play() : clip.pause(); return }
      if (!b.dataset.do) return leave()
      const [verb, what] = b.dataset.do.split(':')
      if (verb === 'go') show(what)
      if (verb === 'play') play(what)
      if (verb === 'start') play(what, true)
      if (verb === 'menu') menu(what)
      if (verb === 'tv') { menu(null); screen.show(what) }
      if (verb === 'song') song.press(what)
      if (verb === 'flip') b.setAttribute('aria-pressed', b.getAttribute('aria-pressed') !== 'true')
      if (verb === 'tick') { b.dataset.word = what; b.setAttribute('aria-pressed', b.getAttribute('aria-pressed') !== 'true') }
    })
    el.addEventListener('keydown', (e) => { if (e.key === 'Escape') el.querySelector('.open') ? menu(null) : leave() })
    return { el, show, stop, leave }
  }
  const tv = document.getElementById('tv')
  const room = document.querySelector('.set')
  const opening = document.querySelector('.opening')
  const screen = device(tv)
  const handset = device(document.getElementById('phone'))
  const devices = [screen, handset]
  let step = null

  let wanted = !still.matches
  let queued = false
  const draw = () => {
    queued = false
    // the pinned part's own height: the browser's bar coming and going does not move it
    const h = stage.offsetHeight
    document.body.style.setProperty('--veil', ease(scrollY / h, 0.3, 0.8).toFixed(3))
    for (const scene of scenes) {
      const box = scene.getBoundingClientRect()
      if (box.bottom < -h || box.top > 2 * h) continue
      let p = clamp(-box.top / (box.height - h))
      if (scene.classList.contains('cinema')) {
        if (still.matches) p = p < 0.2 ? 0 : p < 0.6 ? 0.5 : 1
        const set = (name, value) => scene.style.setProperty(name, value.toFixed(4))
        // the camera starts inside the picture and backs away until the TV is in the room
        const w = tv.offsetWidth, th = tv.offsetHeight
        const near = Math.max(innerWidth / w, h / th) * 1.02
        const zoom = near ** (1 - ease(p, 0.06, 0.36))
        const middle = h - parseFloat(getComputedStyle(room).bottom) - th / 2
        set('--zoom', zoom)
        set('--out', ease(p, 0.06, 0.36))
        scene.style.setProperty('--rise', ((h / 2 - middle) * (zoom - 1) / (near - 1)).toFixed(1) + 'px')
        set('--opening', 1 - ease(p, 0.01, 0.075))
        set('--one', ease(p, 0.34, 0.41) - ease(p, 0.58, 0.63))
        set('--two', ease(p, 0.64, 0.71))
        set('--phone', ease(p, 0.62, 0.84))
        pause.classList.toggle('gone', p > 0.05)
        opening.inert = p > 0.05
        const next = p < 0.38 ? 'film' : p < 0.61 ? 'home' : 'movie'
        if (next !== step) { step = next; screen.show(next); if (next !== 'movie') handset.show('sintel') }
        handset.el.inert = p < 0.8
        const seen = step === 'film' && box.bottom > 0
        if (seen && wanted && video.paused) video.play().catch(() => {})
        if ((!seen || !wanted) && !video.paused) video.pause()
        if (box.bottom < 0) { screen.stop(); handset.stop(); if (song.timer) song.stop() }
      } else {
        // the wall and the tour move from the moment they come into view
        const pass = still.matches ? 0.5 : clamp((h - box.top) / (box.height + h))
        scene.style.setProperty('--p', pass.toFixed(4))
        // each chapter of the tour holds an equal part of its pinned way
        if (scene === tour) chapters.forEach((c, i) => {
          const now = Math.min(chapters.length - 1, Math.floor(p * chapters.length))
          c.classList.toggle('now', i === now)
          c.classList.toggle('past', i < now)
          tour.dataset.now = now
        })
      }
    }
  }
  const ask = () => { if (!queued) { queued = true; requestAnimationFrame(draw) } }

  root.classList.add('js')
  pause.hidden = false
  const label = () => { pause.classList.toggle('paused', !wanted); pause.setAttribute('aria-label', wanted ? pause.dataset.pause : pause.dataset.play) }
  pause.addEventListener('click', () => { wanted = !wanted; label(); ask() })
  label()
  addEventListener('scroll', ask, { passive: true })
  addEventListener('resize', ask)
  still.addEventListener('change', ask)
  draw()

  const risen = new IntersectionObserver((entries) => {
    for (const e of entries) if (e.isIntersecting) { e.target.classList.add('in'); risen.unobserve(e.target) }
  }, { rootMargin: '0px 0px -12% 0px' })
  document.querySelectorAll('.rise').forEach((el) => risen.observe(el))

  // a browser may not see that a cover lying in the tilted wall has come near
  addEventListener('load', () => document.querySelectorAll('.covers img').forEach((i) => { i.loading = 'eager' }))

  const copy = document.getElementById('copy')
  const word = copy.textContent
  if (!navigator.clipboard) copy.hidden = true
  copy.addEventListener('click', async () => {
    await navigator.clipboard.writeText(document.getElementById('commands').textContent)
    copy.textContent = copy.dataset.done
    setTimeout(() => { copy.textContent = word }, 2000)
  })
}
