'use strict'

const root = document.documentElement
const main = document.querySelector('main')

function ago(time) {
	const minutes = Math.floor((Date.now() - time) / 60000)
	if (minutes < 1) return 'just now'
	if (minutes < 60) return minutes + 'm ago'
	return minutes < 48 * 60 ? Math.floor(minutes / 60) + 'h ago' : Math.floor(minutes / 1440) + 'd ago'
}

// --- What the user does to stories ---

// act logs an action, so that it survives being offline, and sends it.
async function act(address, ids, state, body = {}) {
	const at = Date.now()
	await actions.add({address, ids, state, body: {...body, at}, sent: 0})
	send()
}

let sending
function send() {
	return sending ??= sendAll().catch(() => {}).finally(() => sending = null)
}

async function sendAll() {
	for (;;) {
		const action = (await actions.all()).find(a => !a.sent)
		if (!action) return
		const res = await fetch(action.address, {method: 'POST', body: new URLSearchParams(action.body), keepalive: true, signal: AbortSignal.timeout(20000)})
		if (res.status === 401) return location.assign('/login')
		if (res.status >= 500) return // try again later
		await actions.put({...action, sent: Date.now()})
		showUnread(res)
	}
}

// showUnread updates the dots in the bar.
function showUnread(res) {
	if (!res.headers.has('X-Unread-Feeds')) return
	const ids = res.headers.get('X-Unread-Feeds').split(',')
	document.querySelectorAll('.bar [data-feed]').forEach(a => a.classList.toggle('new', ids.includes(a.dataset.feed)))
}

function showSaved(story, saved) {
	const mark = story.querySelector('[data-saved]')
	if (mark) mark.hidden = !saved
	const button = story.querySelector('[data-act=saved]')
	if (!button) return
	button.setAttribute('aria-pressed', saved)
	button.querySelector('span').textContent = saved ? 'Saved' : 'Save'
}

// localState sums up the logged actions the page does not show yet: all of
// them on an offline copy, only unsent ones on a page fresh from the server.
async function localState(offline) {
	const state = {}
	for (const a of await actions.all()) {
		if (offline || !a.sent) for (const id of a.ids) state[id] = {...state[id], ...a.state}
	}
	return state
}

const storyID = story => story.dataset.story.split('/').pop()

async function showLocalState() {
	const state = await localState('offline' in root.dataset)
	for (const story of document.querySelectorAll('[data-story]')) {
		const {read, saved} = state[storyID(story)] || {}
		if (saved !== undefined) showSaved(story, saved)
		if (read !== undefined && !story.open) {
			if (read && main.dataset.view === 'unread') story.remove()
			else story.classList.toggle('unread', !read)
		}
	}
}

// --- Opening stories ---

// load fetches a story into its row.
async function load(story) {
	const body = story.querySelector(':scope > .open')
	try {
		const res = await fetch(story.dataset.story)
		if (res.redirected) return location.assign('/login') // the session ended
		if (!res.ok) throw new Error('status ' + res.status)
		const fresh = document.createElement('template')
		fresh.innerHTML = await res.text()
		const open = fresh.content.querySelector('.open')
		const ids = open.dataset.ids.split(',')
		story.querySelector(':scope > summary').replaceWith(fresh.content.querySelector('summary'))
		body.replaceWith(open)
		const {saved} = (await localState(res.headers.has('X-Offline')))[storyID(story)] || {}
		if (saved !== undefined) showSaved(story, saved)
		if (story.classList.contains('unread')) {
			story.classList.remove('unread')
			await act('/read', ids, {read: true}, {ids})
		}
	} catch {
		body.innerHTML = `<p class="bad" role="alert">${navigator.onLine ? 'Could not load the story. Close and open it to try again.'
			: 'This story was not downloaded for offline reading.'}</p>`
	}
}

function close(story) {
	story.open = false
	// The end of a long story is far below its headline.
	if (story.getBoundingClientRect().top < 0) story.scrollIntoView()
}

// Toggle events do not bubble, so listen while they are captured.
document.addEventListener('toggle', e => {
	if (e.target.open && 'story' in e.target.dataset) load(e.target)
}, true)

document.addEventListener('click', e => {
	const button = e.target.closest('[data-act]')
	if (button) {
		const story = button.closest('[data-story]')
		const ids = story.querySelector(':scope > .open').dataset.ids.split(',')
		if (button.dataset.act === 'saved') {
			const saved = button.getAttribute('aria-pressed') !== 'true'
			showSaved(story, saved)
			act(story.dataset.story + '/saved', ids, {saved}, {value: saved ? 1 : 0})
		} else if (button.dataset.act === 'unread') {
			story.classList.add('unread')
			act(story.dataset.story + '/unread', ids, {read: false})
			close(story)
		} else {
			close(story)
		}
	}
	// Tapping the current feed goes back to the top; from there, it reloads.
	const here = e.target.closest('.bar a[aria-current]')
	if (here && scrollY > 0 && here.href === location.href) {
		e.preventDefault()
		scrollTo({top: 0, behavior: 'smooth'})
	}
})

// --- Forms ---

document.addEventListener('submit', async e => {
	const form = e.target
	const stop = message => {
		e.preventDefault()
		if (message) alert(message)
	}
	if (!navigator.onLine) return stop('This needs a connection.')
	if (form.dataset.confirm && !confirm(form.dataset.confirm)) return stop()
	if (form.classList.contains('busy')) return stop()
	form.classList.add('busy')
	if (!form.dataset.then) return

	e.preventDefault()
	try {
		if (form.dataset.then === 'logout') await send()
		const res = await fetch(form.action, {method: 'POST', body: new URLSearchParams(new FormData(form))})
		if (!res.ok) throw new Error('status ' + res.status)
		if (form.dataset.then === 'logout') {
			// Leave nothing to read on this device.
			await actions.clear()
			for (const name of await caches.keys()) await caches.delete(name)
			return location.assign('/login')
		}
		await load(form.closest('[data-story]'))
	} catch {
		alert('Could not save the change. Check your connection, or log in again.')
	}
	form.classList.remove('busy')
})

addEventListener('pageshow', () => document.querySelectorAll('.busy').forEach(f => f.classList.remove('busy')))

// --- The bar ---

// Keep the bar where it was, but never with the current icon out of view.
const bar = document.querySelector('.bar')
if (bar) {
	bar.scrollLeft = sessionStorage.getItem('bar') || 0
	const current = bar.querySelector('[aria-current]')
	if (current) {
		const {left, right} = current.getBoundingClientRect()
		const margin = current.offsetWidth / 2
		if (left < margin) bar.scrollLeft += left - margin
		if (right > bar.clientWidth - margin) bar.scrollLeft += right - bar.clientWidth + margin
	}
	bar.addEventListener('scroll', () => sessionStorage.setItem('bar', bar.scrollLeft), {passive: true})
}

// --- Offline copy ---

const FRESH = 10 * 60 * 1000 // do not download again within this time
const offline = document.querySelector('#offline')

async function copyInfo() {
	const res = await caches.match('/offline-meta')
	return res ? res.json() : null
}

async function showCopy(note) {
	if (!offline) return
	const info = await copyInfo()
	// Photos arrive last, and may take a while: count what is there.
	const photos = (await (await caches.open('photos')).keys()).length
	offline.querySelector('[data-status]').textContent = note || (info
		? `${info.stories} stories and ${photos} photos on this device, updated ${ago(info.time)}.` : 'Nothing downloaded yet.')
}

async function download(force) {
	if (!navigator.onLine) return
	await send() // so that the copy includes it
	const info = await copyInfo()
	if (sessionStorage.getItem('refreshed')) force = true // there may be new stories
	sessionStorage.removeItem('refreshed')
	const photos = localStorage.getItem('photos') !== 'off'
	if (!force && info && Date.now() - info.time < FRESH) return
	const {active} = await navigator.serviceWorker.ready
	active.postMessage({type: 'download', photos})
	showCopy('Downloading…')
}

if (bar) {
	showLocalState().catch(() => {})
	if ('offline' in root.dataset) {
		const note = document.createElement('p')
		note.className = 'note'
		note.setAttribute('role', 'status')
		note.textContent = `Offline copy from ${ago(Number(root.dataset.offline))}`
		main.prepend(note)
		addEventListener('online', () => {
			note.innerHTML = '<a href="">Back online. Tap to refresh.</a>'
		})
	}
	if ('serviceWorker' in navigator && 'caches' in window) {
		navigator.serviceWorker.register('/sw.js').then(() => download()).catch(() => {})
		navigator.serviceWorker.addEventListener('message', e => showCopy(e.data.type === 'failed' ? 'The download did not finish. It will be tried again.' : ''))
		navigator.storage?.persist?.()
		showCopy()
		addEventListener('online', () => download())
		document.addEventListener('visibilitychange', () => {
			if (document.visibilityState === 'visible') download()
		})
	} else {
		send()
		if (offline) offline.querySelector('[data-status]').textContent = 'Offline reading needs HTTPS and a recent browser.'
	}
}

if (offline) {
	const photos = offline.querySelector('[name=photos]')
	photos.checked = localStorage.getItem('photos') !== 'off'
	photos.addEventListener('change', () => {
		localStorage.setItem('photos', photos.checked ? 'on' : 'off')
		download(true)
	})
	offline.querySelector('button').addEventListener('click', () => download(true))
}

// --- Refreshing the list ---

if (main.dataset.view) {
	const PULL = 90 // px to pull
	const pill = document.createElement('button')
	pill.type = 'button'
	pill.className = 'pill'
	pill.setAttribute('aria-live', 'polite')
	pill.inert = true
	document.body.append(pill)

	// place moves the pill in, from 0 (hidden) to 1.
	const place = part => {
		pill.style.setProperty('--y', `${(part - 1) * 5}rem`)
		pill.inert = part < 1
	}
	const show = text => {
		pill.textContent = text
		place(1)
	}
	const reload = () => {
		sessionStorage.setItem('refreshed', '1')
		scrollTo(0, 0)
		location.reload()
	}

	let busy = false
	const refresh = async () => {
		busy = true
		show('Checking feeds…')
		try {
			await send()
			const res = await fetch('/check', {method: 'POST', signal: AbortSignal.timeout(20000)})
			if (res.status === 401) return location.assign('/login')
			if (!res.ok) throw new Error('status ' + res.status)
			reload()
		} catch {
			show(navigator.onLine ? 'Could not reach the server' : 'No connection')
			setTimeout(() => { place(0); busy = false }, 2500)
		}
	}

	// Safari and other browsers have their own pull to refresh in tabs. An
	// app on the Home Screen does not.
	if (navigator.standalone || matchMedia('(display-mode: standalone)').matches) {
		let start = null, pulled = 0
		addEventListener('touchstart', e => {
			const ready = !busy && scrollY <= 0 && e.touches.length === 1 && !e.target.closest('.bar, .pill')
			start = ready ? {x: e.touches[0].clientX, y: e.touches[0].clientY} : null
			pulled = 0
		}, {passive: true})
		addEventListener('touchmove', e => {
			if (!start) return
			const x = e.touches[0].clientX - start.x, y = e.touches[0].clientY - start.y
			// Scrolling down, swiping sideways and pinching are something else.
			if (e.touches.length > 1 || scrollY > 0 || (!pulled && Math.abs(x) > Math.abs(y))) {
				if (pulled) place(0)
				pill.classList.remove('pulling')
				start = null
				return
			}
			pulled = Math.max(y, 0)
			pill.classList.add('pulling')
			pill.textContent = pulled >= PULL ? 'Release to refresh' : 'Pull to refresh'
			place(Math.min(pulled / PULL, 1))
		}, {passive: true})
		const end = e => {
			if (!start) return
			start = null
			pill.classList.remove('pulling')
			if (e.type === 'touchend' && pulled >= PULL) refresh()
			else place(0)
		}
		addEventListener('touchend', end)
		addEventListener('touchcancel', end)
	}

	// Coming back to the app: offer new stories, but leave the list alone.
	const {view, feed, newest} = main.dataset
	const lookForNews = async () => {
		if (busy || view === 'saved' || new URLSearchParams(location.search).has('before')) return
		try {
			const res = await fetch(`/news?after=${newest}&feed=${feed}`)
			if (!res.ok || res.redirected) return
			const count = Number(await res.text())
			if (count > 0 && !busy) show(count === 1 ? '1 new story' : `${count} new stories`)
		} catch {
			// Offline: nothing to offer.
		}
	}
	document.addEventListener('visibilitychange', () => {
		if (document.visibilityState === 'visible') lookForNews()
	})
	pill.addEventListener('click', () => { if (!busy) reload() })
}
