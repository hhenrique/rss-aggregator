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

// count changes a number at the end of the list by one story.
function count(name, up) {
	const el = document.querySelector(`[data-count=${name}]`)
	if (el) el.textContent = Math.max(0, Number(el.textContent) + (up ? 1 : -1))
}

function showRead(story, read) {
	if (story.classList.contains('unread') === !read) return
	story.classList.toggle('unread', !read)
	count('unread', !read)
}

// Which stories were counted as starred. Their rows cannot tell: opening a story
// replaces its row, maybe with an offline copy from before it was starred.
const countedStarred = new WeakMap()

function showStarred(story, starred) {
	const mark = story.querySelector('[data-starred]')
	if (starred !== (countedStarred.get(story) ?? !mark?.hidden)) count('starred', starred)
	countedStarred.set(story, starred)
	if (mark) mark.hidden = !starred
	const button = story.querySelector('[data-act=starred]')
	if (!button) return
	button.setAttribute('aria-pressed', starred)
	button.querySelector('span').textContent = starred ? 'Starred' : 'Star'
}

// itemIDs lists the items of a story that the user has seen.
function itemIDs(story) {
	const {ids} = story.querySelector(':scope > .open').dataset
	return (ids || story.dataset.ids || storyID(story)).split(',')
}

function setStarred(story, starred) {
	showStarred(story, starred)
	act(story.dataset.story + '/starred', itemIDs(story), {starred}, {value: starred ? 1 : 0})
}

function setRead(story, read) {
	const ids = itemIDs(story)
	showRead(story, read)
	if (read) act('/read', ids, {read}, {ids})
	else act(story.dataset.story + '/unread', ids, {read})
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
		const {read, starred} = state[storyID(story)] || {}
		if (starred !== undefined) showStarred(story, starred)
		if (read !== undefined && !story.open) {
			showRead(story, read)
			if (read && main.dataset.view === 'unread') story.remove()
		}
	}
}

// --- Opening stories ---

// fill puts a story from the server or the offline copy in its row, and
// returns the IDs of its items.
async function fill(story, text, offline) {
	const fresh = document.createElement('template')
	fresh.innerHTML = text
	const open = fresh.content.querySelector('.open')
	story.querySelector(':scope > summary').replaceWith(fresh.content.querySelector('summary'))
	story.querySelector(':scope > .open').replaceWith(open)
	const {starred} = (await localState(offline))[storyID(story)] || {}
	if (starred !== undefined) showStarred(story, starred)
	return open.dataset.ids.split(',')
}

// summarize has the server summarize a story. That can take a while: the
// server finishes even if the app is closed, and has the summary next time.
async function summarize(story, button) {
	const problem = story.querySelector('[data-problem]')
	const label = button.textContent
	button.disabled = true
	button.textContent = 'Reading…'
	problem.hidden = true
	try {
		if (!navigator.onLine) throw new Error('This needs a connection.')
		let res
		try {
			res = await fetch(story.dataset.story + '/summary', {
				method: 'POST', body: new URLSearchParams({again: button.dataset.again || ''}), signal: AbortSignal.timeout(110000),
			})
		} catch {
			throw new Error('No answer from the server. Try again in a moment.')
		}
		if (res.status === 401) return location.assign('/login')
		const text = await res.text()
		if (!res.ok) throw new Error(res.status === 502 && !res.headers.get('Content-Type')?.startsWith('text/html') && text
			|| 'Could not summarize the story.')
		await fill(story, text, false)
		keep(story.dataset.story, text)
	} catch (e) {
		button.disabled = false
		button.textContent = label
		problem.textContent = e.message
		problem.hidden = false
	}
}

// keep updates a story in the offline copy, if it is there.
async function keep(address, text) {
	try {
		const cache = await caches.open('pages')
		if (await cache.match(address)) {
			await cache.put(address, new Response(text, {headers: {'Content-Type': 'text/html; charset=utf-8', 'X-Offline': '1'}}))
		}
	} catch {
		// No offline copy on this device.
	}
}

// load fetches a story into its row.
async function load(story) {
	const body = story.querySelector(':scope > .open')
	try {
		const res = await fetch(story.dataset.story)
		if (res.redirected) return location.assign('/login') // the session ended
		if (!res.ok) throw new Error('status ' + res.status)
		const ids = await fill(story, await res.text(), res.headers.has('X-Offline'))
		if (story.classList.contains('unread')) {
			showRead(story, true)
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
		if (button.dataset.act === 'starred') {
			setStarred(story, button.getAttribute('aria-pressed') !== 'true')
		} else if (button.dataset.act === 'summary') {
			summarize(story, button)
		} else if (button.dataset.act === 'unread') {
			setRead(story, false)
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

// ChatGPT reads the story from /summarize/ID, which is open for the story tapped
// last. The address must differ by story: ChatGPT keeps copies of pages.
const askChatGPT = id => 'https://chatgpt.com/?q=' + encodeURIComponent(`Open ${location.origin}/summarize/${id} `
	+ 'and give its headline, then summarize the story in one or two sentences and 3 to 5 bullet points. '
	+ 'If there are several articles, say how they differ. Use only what the page says, and tell me if you cannot open it.')

// iOS opens links to ChatGPT in its app, which keeps every request in the
// history. These forms of the address go to a browser instead. Firefox Focus
// comes first: in Safari, ChatGPT can show an earlier story again. If nothing
// happens, as without Focus, the next tap uses the next form. Apple does not
// document the one for Safari, so the normal link comes last.
const browsers = [
	address => 'firefox-focus://open-url?url=' + encodeURIComponent(address),
	address => 'x-safari-' + address,
]
let browser = 0
let stopWatching = () => {}
const iOS = /iPhone|iPad/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)
document.addEventListener('click', e => {
	const link = e.target.closest('a.ask')
	if (!link) return
	// Do not wait for this: the browser only opens links right after a tap.
	const story = link.closest('[data-story]')
	const address = askChatGPT(storyID(story))
	fetch(story.dataset.story + '/share', {
		method: 'POST', body: new URLSearchParams({at: Date.now()}), keepalive: true,
	}).catch(() => {})
	link.href = address
	link.target = '_blank'
	stopWatching()
	const used = browser
	if (!iOS || used === browsers.length) return
	link.href = browsers[used](address)
	link.removeAttribute('target')
	const timer = setTimeout(() => { browser = used + 1 }, 2000)
	// Leaving late still counts: iOS may ask first whether to open the browser.
	const leave = () => {
		stopWatching()
		browser = used
	}
	stopWatching = () => {
		clearTimeout(timer)
		document.removeEventListener('visibilitychange', leave)
	}
	document.addEventListener('visibilitychange', leave)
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

// --- Swiping stories ---

// Left switches between read and unread, right between starred and not.
let swiping = null // the story being swiped
if (main.dataset.view) {
	const FAR = 80 // px to swipe
	const EDGE = 24 // px at the sides, where iOS has its own gestures
	let row = null, start, x, swiped = 0

	const isStarred = story => !story.querySelector('[data-starred]').hidden
	const label = (side, text) => {
		const el = document.createElement('span')
		el.className = 'swipe ' + side
		el.setAttribute('aria-hidden', 'true')
		el.textContent = text
		row.append(el)
	}
	const move = () => {
		// Beyond the point where it counts, the row follows more slowly.
		const far = Math.abs(x) - FAR
		row.style.transform = `translateX(${far > 0 ? Math.sign(x) * (FAR + far / 3) : x}px)`
		row.querySelectorAll('.swipe').forEach(el => el.classList.toggle('ready', far >= 0))
	}
	const end = act => {
		if (swiping) {
			const story = swiping, moved = row
			swiped = Date.now()
			if (act && x <= -FAR) setRead(story, story.classList.contains('unread'))
			if (act && x >= FAR) setStarred(story, !isStarred(story))
			moved.classList.add('back')
			moved.style.transform = ''
			setTimeout(() => {
				if (row === moved) return // swiped again already
				moved.classList.remove('back')
				moved.querySelectorAll('.swipe').forEach(el => el.remove())
			}, 200)
		}
		swiping = row = null
	}

	addEventListener('touchstart', e => {
		end(false)
		const {clientX, clientY} = e.touches[0]
		const target = e.target.closest('[data-story] > summary')
		if (!target || e.touches.length > 1 || clientX < EDGE || clientX > innerWidth - EDGE) return
		row = target
		start = {x: clientX, y: clientY}
	}, {passive: true})
	addEventListener('touchmove', e => {
		if (!row) return
		if (e.touches.length > 1) return end(false)
		x = e.touches[0].clientX - start.x
		if (!swiping) {
			const y = Math.abs(e.touches[0].clientY - start.y)
			if (Math.max(Math.abs(x), y) < 10) return // not clear yet
			if (Math.abs(x) < y * 1.5) return end(false) // scrolling
			swiping = row.parentElement
			row.classList.remove('back')
			row.querySelectorAll('.swipe').forEach(el => el.remove())
			label('right', isStarred(swiping) ? 'Unstar' : 'Star')
			label('left', swiping.classList.contains('unread') ? 'Read' : 'Unread')
		}
		move()
	}, {passive: true})
	addEventListener('touchend', () => end(true))
	addEventListener('touchcancel', () => end(false))
	// A swipe must not also open the story.
	addEventListener('click', e => {
		if (Date.now() - swiped < 300 && e.target.closest('[data-story] > summary')) e.preventDefault()
	}, true)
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
			if (swiping || e.touches.length > 1 || scrollY > 0 || (!pulled && Math.abs(x) > Math.abs(y))) {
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
		if (busy || view === 'starred' || new URLSearchParams(location.search).has('before')) return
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
