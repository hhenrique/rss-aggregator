'use strict'

// load fetches a story into its row, which also marks it as read.
async function load(story) {
	const body = story.querySelector(':scope > .open')
	try {
		const res = await fetch(story.dataset.story)
		if (res.redirected) return location.assign('/login') // the session ended
		if (!res.ok) throw new Error('status ' + res.status)
		const fresh = document.createElement('template')
		fresh.innerHTML = await res.text()
		story.querySelector(':scope > summary').replaceWith(fresh.content.querySelector('summary'))
		body.replaceWith(fresh.content.querySelector('.open'))
		story.classList.remove('unread')
	} catch {
		body.innerHTML = '<p class="bad" role="alert">Could not load the story. Check your connection, then close and open it again.</p>'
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

document.addEventListener('change', e => {
	if ('autosubmit' in e.target.dataset) e.target.form.submit()
})

document.addEventListener('click', e => {
	if (e.target.closest('[data-close]')) close(e.target.closest('[data-story]'))
})
