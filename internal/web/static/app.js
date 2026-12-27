'use strict'

// load fetches a story into its row, which also marks it as read.
async function load(story) {
	const body = story.querySelector(':scope > .open')
	try {
		const res = await fetch(story.dataset.story)
		if (res.redirected) return location.assign('/login') // the session ended
		if (!res.ok) throw new Error('status ' + res.status)
		showUnread(res)
		const fresh = document.createElement('template')
		fresh.innerHTML = await res.text()
		story.querySelector(':scope > summary').replaceWith(fresh.content.querySelector('summary'))
		body.replaceWith(fresh.content.querySelector('.open'))
		story.classList.remove('unread')
	} catch {
		body.innerHTML = '<p class="bad" role="alert">Could not load the story. Check your connection, then close and open it again.</p>'
	}
}

// showUnread updates the dots in the bar.
function showUnread(res) {
	const ids = (res.headers.get('X-Unread-Feeds') || '').split(',')
	document.querySelectorAll('.bar [data-feed]').forEach(a => a.classList.toggle('new', ids.includes(a.dataset.feed)))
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

document.addEventListener('submit', async e => {
	const form = e.target
	if (form.dataset.confirm && !confirm(form.dataset.confirm)) return e.preventDefault()
	if (form.classList.contains('busy')) return e.preventDefault()
	form.classList.add('busy')
	if (!form.dataset.then) return

	// Actions on a story happen in place, to keep the reading position.
	e.preventDefault()
	const story = form.closest('[data-story]')
	try {
		const res = await fetch(form.action, {method: 'POST', body: new URLSearchParams(new FormData(form))})
		if (!res.ok) throw new Error('status ' + res.status)
		showUnread(res)
		if (form.dataset.then === 'reload') {
			await load(story)
		} else {
			story.classList.add('unread')
			close(story)
		}
	} catch {
		alert('Could not save the change. Check your connection, or log in again.')
	}
	form.classList.remove('busy')
})

addEventListener('pageshow', () => document.querySelectorAll('.busy').forEach(f => f.classList.remove('busy')))

document.addEventListener('click', e => {
	if (e.target.closest('[data-close]')) close(e.target.closest('[data-story]'))
	// Tapping the current feed goes back to the top; from there, it reloads.
	const here = e.target.closest('.bar a[aria-current]')
	if (here && scrollY > 0 && here.href === location.href) {
		e.preventDefault()
		scrollTo({top: 0, behavior: 'smooth'})
	}
})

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
