'use strict'

importScripts('/static/db.js')

const PAGES = 'pages' // lists, stories and what they need
const PHOTOS = 'photos'
const META = '/offline-meta'
const LIST_PAGES = 4 // of the main list, 50 stories each
const MAX_PHOTOS = 250
const PATIENCE = 3000 // ms to wait for the server when there is a copy

addEventListener('install', () => skipWaiting())
addEventListener('activate', e => e.waitUntil(clients.claim()))

const decode = s => s.replace(/&#(\d+);/g, (_, n) => String.fromCodePoint(n)).replaceAll('&lt;', '<').replaceAll('&gt;', '>')
	.replaceAll('&quot;', '"').replaceAll('&amp;', '&')
const find = (text, re) => [...new Set([...text.matchAll(re)].map(m => decode(m[1])))]

// key maps a list address to one spelling: "/" is "/?view=unread".
function key(address) {
	const url = new URL(address, location.origin)
	if (url.pathname !== '/') return url.pathname + url.search
	const q = url.searchParams
	return `/?view=${q.get('view') || 'unread'}&feed=${q.get('feed') || 0}&before=${q.get('before') || ''}`
}

const wait = ms => new Promise(resolve => setTimeout(resolve, ms))

// --- Serving ---

addEventListener('fetch', e => {
	const {request} = e
	if (request.method !== 'GET') return
	const url = new URL(request.url)
	if (url.origin !== location.origin) {
		if (request.destination === 'image') e.respondWith(cacheFirst(PHOTOS, request, request.url))
	} else if (url.pathname.startsWith('/static/') || url.pathname.endsWith('/icon')) {
		e.respondWith(cacheFirst(PAGES, request, key(request.url)))
	} else if (request.mode === 'navigate' || url.pathname.startsWith('/items/')) {
		e.respondWith(networkFirst(request))
	}
})

async function cacheFirst(name, request, cacheKey) {
	return await (await caches.open(name)).match(cacheKey) || fetch(request)
}

async function networkFirst(request) {
	const copy = await (await caches.open(PAGES)).match(key(request.url))
	const network = fetch(request)
	try {
		if (!copy) return await network
		const res = await Promise.race([network, wait(PATIENCE)])
		if (res && res.status < 500) return res
	} catch {
		// Offline.
	}
	network.catch(() => {}) // it may still fail after we gave up on it
	if (copy) return copy
	if (request.mode !== 'navigate') return Response.error()
	return new Response(`<!DOCTYPE html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Offline</title><style>:root{color-scheme:light dark}body{font:1.1rem/1.5 system-ui,sans-serif;padding:20vh 2rem;text-align:center}
a{display:inline-block;padding:1rem;color:light-dark(#b8430f,#ff9861)}</style><p>This page needs a connection.</p><a href="/">Back to your stories</a></html>`,
	{status: 503, headers: {'Content-Type': 'text/html; charset=utf-8'}})
}

// --- Downloading ---

let running

addEventListener('message', e => {
	if (e.data.type !== 'download') return
	running ??= download(e.data.photos).finally(() => running = null)
	e.waitUntil(running.then(() => tell({type: 'downloaded'}), error => tell({type: 'failed', error: String(error)})))
})

async function tell(message) {
	for (const client of await clients.matchAll()) client.postMessage(message)
}

async function text(address) {
	// A redirect means that the session ended.
	const res = await fetch(address, {redirect: 'error', cache: 'no-cache'})
	if (!res.ok) throw new Error(`${address}: status ${res.status}`)
	return res.text()
}

// each runs fn on all items, a few at a time.
async function each(items, fn) {
	const queue = [...items]
	await Promise.all(Array.from({length: 4}, async () => {
		while (queue.length) await fn(queue.shift())
	}))
}

async function download(withPhotos) {
	const started = Date.now()
	const pages = new Map()
	let next = '/'
	for (let i = 0; i < LIST_PAGES && next; i++) {
		const page = await text(next)
		pages.set(next, page)
		next = find(page, /href="(\/\?view=unread&(?:amp;)?before=[^"]+)"/g)[0]
	}
	await each([...find(pages.get('/'), /href="(\/\?feed=\d+)"/g), '/?view=starred', '/?view=all'],
		async address => pages.set(address, await text(address)))

	const all = [...pages.values()].join('')
	const ids = find(all, /data-story="\/items\/(\d+)"/g)
	const stories = {}
	for (let i = 0; i < ids.length; i += 100) {
		Object.assign(stories, JSON.parse(await text('/stories?ids=' + ids.slice(i, i + 100))))
	}

	// Everything arrived: replace the previous copy.
	const cache = await caches.open(PAGES)
	const keep = new Set([META])
	const put = async (address, res) => {
		keep.add(key(address))
		await cache.put(key(address), res)
	}
	await each(find(all, /(?:src|href)="(\/static\/[^"]+|\/feeds\/\d+\/icon\?v=\d+)"/g), async address => {
		keep.add(key(address))
		if (address.includes('?v=') && await cache.match(key(address))) return
		const res = await fetch(address)
		if (res.ok) await put(address, res)
	})
	const headers = {'Content-Type': 'text/html; charset=utf-8', 'X-Offline': '1'}
	for (const id in stories) await put('/items/' + id, new Response(stories[id], {headers}))
	for (const [address, page] of pages) {
		await put(address, new Response(page.replace('<html', `<html data-offline="${started}"`), {headers}))
	}
	const meta = {time: started, stories: Object.keys(stories).length}
	await cache.put(META, new Response(JSON.stringify(meta)))
	for (const req of await cache.keys()) {
		const {pathname, search} = new URL(req.url)
		if (!keep.has(pathname + search)) await cache.delete(req)
	}
	// This copy shows the effect of everything sent before it was made.
	for (const a of await actions.all()) {
		if (a.sent && a.sent < started) await actions.remove(a.seq)
	}

	const photos = await caches.open(PHOTOS)
	const wanted = withPhotos
		? find(ids.map(id => stories[id] || '').join(''), /<img[^>]+src="(https:[^"]+)"/g).slice(0, MAX_PHOTOS).map(address => new URL(address).href) : []
	const have = new Set()
	for (const req of await photos.keys()) {
		if (wanted.includes(req.url)) have.add(req.url)
		else await photos.delete(req)
	}
	await each(wanted.filter(address => !have.has(address)), async address => {
		try {
			await photos.put(address, await fetch(address, {mode: 'no-cors', credentials: 'omit', referrerPolicy: 'no-referrer', signal: AbortSignal.timeout(20000)}))
		} catch {
			// One photo less, or no space left. The next download tries again.
		}
	})
}
