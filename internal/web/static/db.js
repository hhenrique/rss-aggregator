'use strict'

// The log of what the user did to stories on this device. Entries are kept
// until they were sent AND a newer offline copy has been downloaded, because
// an older copy does not show their effect. Shared by app.js and sw.js.
const actions = (() => {
	let opened
	const open = () => opened ??= new Promise((resolve, reject) => {
		const req = indexedDB.open('reader', 1)
		req.onupgradeneeded = () => req.result.createObjectStore('actions', {keyPath: 'seq', autoIncrement: true})
		req.onsuccess = () => resolve(req.result)
		req.onerror = () => { opened = null; reject(req.error) }
	})
	const run = async (mode, fn) => {
		const tx = (await open()).transaction('actions', mode)
		const req = fn(tx.objectStore('actions'))
		return new Promise((resolve, reject) => {
			tx.oncomplete = () => resolve(req.result)
			tx.onerror = tx.onabort = () => reject(tx.error)
		})
	}
	return {
		all: () => run('readonly', s => s.getAll()), // in order
		add: action => run('readwrite', s => s.add(action)),
		put: action => run('readwrite', s => s.put(action)),
		remove: seq => run('readwrite', s => s.delete(seq)),
		clear: () => run('readwrite', s => s.clear()),
	}
})()
