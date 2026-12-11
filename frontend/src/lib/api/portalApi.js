// Client of the company portal API. The portal app imports only this file for
// server calls, never api.js or apiProxy.js, so no admin route ends up in its
// build. Every request sends X-Portal, which the server requires on all portal
// API calls. Response shapes: plans/company-portal-api-shapes.md.
import { goto } from '$app/navigation';
import { getJSON, postJSON, deleteReq, newResponse } from './client.js';

const BASE = '/api/portal/v1';
const PORTAL_HEADERS = Object.freeze({ 'X-Portal': '1' });

/**
 * @typedef {import('./client.js').ApiResponse} ApiResponse
 */

/**
 * @typedef {object} PortalListQuery
 * @property {number} [currentPage]
 * @property {number} [page]
 * @property {number} [perPage]
 * @property {string} [sortBy]
 * @property {string} [sortOrder]
 * @property {string} [search]
 */

// the session ran out or never existed: start over at the login page
const onUnauthorized = () => {
	if (window.location.pathname !== '/login/') {
		goto('/login/', { replaceState: true });
	}
};

/**
 * @param {ApiResponse} res
 * @param {boolean} redirect
 * @returns {ApiResponse}
 */
const handle = (res, redirect) => {
	if (redirect && res.statusCode === 401) {
		onUnauthorized();
	}
	return res;
};

const get = async (path, redirect = true) => handle(await getJSON(BASE + path, PORTAL_HEADERS), redirect);
const post = async (path, data = {}, redirect = true) =>
	handle(await postJSON(BASE + path, data, PORTAL_HEADERS), redirect);
const del = async (path) => handle(await deleteReq(BASE + path, PORTAL_HEADERS), true);

const enc = encodeURIComponent;

/**
 * Builds the paging query. sortBy is a table column label, sent lowercased
 * with spaces as underscores, as the admin API does.
 * @param {PortalListQuery} [query]
 * @returns {string}
 */
export const listQuery = (query = {}) => {
	const page = Math.max(1, Number(query.currentPage || query.page) || 1);
	const perPage = Math.min(100, Math.max(1, Number(query.perPage) || 10));
	const params = new URLSearchParams();
	params.set('offset', String((page - 1) * perPage));
	params.set('limit', String(perPage));
	if (query.sortBy) {
		params.set('sortBy', query.sortBy.toLowerCase().replace(/\s+/g, '_'));
		params.set('sortOrder', query.sortOrder === 'desc' ? 'desc' : 'asc');
	}
	if (query.search) {
		params.set('search', query.search);
	}
	return params.toString();
};

/**
 * True when the host answered as if no portal exists there: a plain 404 or a
 * server that is not the portal API at all.
 * @param {ApiResponse} res
 */
export const isPortalUnavailable = (res) =>
	!res.success &&
	(res.statusCode === 404 || res.statusCode === 502 || res.statusCode === 503) &&
	res.error === 'invalid JSON in response';

/**
 * URL of a branding image. Loaded by an img element, so it carries no header.
 * @param {string} slot
 * @param {string|number} version
 */
export const brandingImageURL = (slot, version) =>
	`${BASE}/branding/image/${enc(slot)}?v=${enc(String(version ?? ''))}`;

/** URL that starts the company SSO login, a browser navigation */
export const ssoLoginURL = `${BASE}/sso/login`;

/**
 * True for a login URL from SSO discover that stays on the SSO login route of
 * this portal, so the page never navigates to anything else.
 * @param {unknown} url
 */
export const isSSOLoginURL = (url) => {
	if (typeof url !== 'string' || !url.startsWith(`${ssoLoginURL}?`)) return false;
	try {
		const parsed = new URL(url, window.location.origin);
		return parsed.origin === window.location.origin && parsed.pathname === ssoLoginURL;
	} catch (_) {
		return false;
	}
};

/**
 * Downloads a file with the portal header and saves it in the browser.
 * @param {string} path
 * @param {string} fallbackName
 * @returns {Promise<ApiResponse>}
 */
const download = async (path, fallbackName) => {
	const res = await fetch(BASE + path, {
		method: 'GET',
		credentials: 'same-origin',
		headers: PORTAL_HEADERS
	});
	if (!res.ok) {
		let error = 'Download failed';
		try {
			const body = await res.json();
			if (body?.error) error = body.error;
		} catch (_) {
			// the error body was not JSON
		}
		return handle(newResponse(false, res.status, error, null), true);
	}
	const blob = await res.blob();
	const disposition = res.headers.get('Content-Disposition') || '';
	const match = disposition.match(/filename="?([^"]+)"?/);
	const objectURL = URL.createObjectURL(blob);
	const link = document.createElement('a');
	link.href = objectURL;
	link.download = match ? match[1] : fallbackName;
	document.body.appendChild(link);
	link.click();
	link.remove();
	URL.revokeObjectURL(objectURL);
	return newResponse(true, res.status, '', null);
};

export const portalApi = {
	branding: {
		get: () => get('/branding', false)
	},
	login: {
		/** @param {string} username @param {string} password */
		password: (username, password) => post('/login', { username, password }, false),
		/** @param {string} code */
		totp: (code) => post('/login/totp', { code }, false),
		totpSetup: () => get('/login/totp-setup', false),
		/** @param {string} code */
		totpSetupVerify: (code) => post('/login/totp-setup', { code }, false),
		/** the second factors of the login step: totp and passkey */
		mfa: () => get('/login/mfa', false),
		passkeyBegin: () => post('/login/passkey/begin', {}, false),
		/** @param {string} ceremony @param {object} credential */
		passkey: (ceremony, credential) => post('/login/passkey', { ceremony, credential }, false),
		passkeySetupBegin: () => post('/login/passkey-setup/begin', {}, false),
		/** @param {string} ceremony @param {string} name @param {object} credential */
		passkeySetup: (ceremony, name, credential) =>
			post('/login/passkey-setup', { ceremony, name, credential }, false),
		/** @param {string} password */
		passwordRenew: (password) => post('/login/password-renew', { password }, false),
		/** ends the login step, a full session is kept */
		cancel: () => post('/login/cancel', {}, false)
	},
	sso: {
		/** shared login host only: the email domain picks the company SSO @param {string} email */
		discover: (email) => post('/sso/discover', { email }, false)
	},
	session: {
		/** signedIn only, answers 200 with or without a session */
		state: () => get('/session/state', false),
		get: () => get('/session', false),
		logout: () => post('/logout', {}, false)
	},
	account: {
		/** @param {string} currentPassword @param {string} newPassword */
		changePassword: (currentPassword, newPassword) =>
			post('/account/password', { currentPassword, newPassword }),
		/** @param {PortalListQuery} query */
		sessions: (query) => get(`/account/sessions?${listQuery(query)}`),
		/** @param {string} id */
		revokeSession: (id) => del(`/account/sessions/${enc(id)}`),
		passkeys: () => get('/account/passkeys'),
		/** @param {string} password */
		passkeyBegin: (password) => post('/account/passkeys/begin', { password }),
		/** @param {string} ceremony @param {string} name @param {object} credential */
		addPasskey: (ceremony, name, credential) =>
			post('/account/passkeys', { ceremony, name, credential }),
		/** @param {string} id @param {string} password */
		removePasskey: (id, password) => post(`/account/passkeys/${enc(id)}/remove`, { password })
	},
	dashboard: {
		get: () => get('/dashboard')
	},
	campaigns: {
		/** @param {'active'|'completed'|'upcoming'} state @param {PortalListQuery} query */
		list: (state, query) => get(`/campaigns?state=${enc(state)}&${listQuery(query)}`),
		/** @param {string} id */
		get: (id) => get(`/campaigns/${enc(id)}`),
		/** @param {string} id @param {string} by */
		groups: (id, by) => get(`/campaigns/${enc(id)}/groups?by=${enc(by)}`),
		/** @param {string} id @param {PortalListQuery} query */
		recipients: (id, query) => get(`/campaigns/${enc(id)}/recipients?${listQuery(query)}`),
		/** @param {string} id @param {PortalListQuery} query */
		timeline: (id, query) => get(`/campaigns/${enc(id)}/timeline?${listQuery(query)}`),
		/** @param {string} id */
		downloadReport: (id) => download(`/campaigns/${enc(id)}/report.pdf`, 'campaign-report.pdf'),
		/** @param {string} id */
		details: (id) => get(`/campaigns/${enc(id)}/details`),
		/**
		 * The address of a preview the details gave a key for. It is opened in
		 * a frame or a new tab: the server renders it and serves it sandboxed.
		 * @param {string} id @param {string} key
		 */
		previewURL: (id, key) => `${BASE}/campaigns/${enc(id)}/details/${enc(key)}`,
		/** @param {string} id */
		allowListing: (id) => get(`/campaigns/${enc(id)}/allow-listing`)
	},
	programs: {
		/** @param {'active'|'completed'|'upcoming'} state @param {PortalListQuery} query */
		list: (state, query) => get(`/programs?state=${enc(state)}&${listQuery(query)}`),
		/** @param {string} id */
		get: (id) => get(`/programs/${enc(id)}`),
		/** @param {string} id @param {string} [from] @param {string} [to] */
		timeline: (id, from = '', to = '') => {
			const q = from && to ? `?from=${enc(from)}&to=${enc(to)}` : '';
			return get(`/programs/${enc(id)}/timeline${q}`);
		},
		/** @param {string} id @param {string} by */
		groups: (id, by) => get(`/programs/${enc(id)}/groups?by=${enc(by)}`),
		/** @param {string} id @param {PortalListQuery} query */
		recipients: (id, query) => get(`/programs/${enc(id)}/recipients?${listQuery(query)}`),
		/** @param {string} id @param {string} recipientID */
		recipientSchedule: (id, recipientID) =>
			get(`/programs/${enc(id)}/recipients/${enc(recipientID)}/schedule`),
		/** @param {string} id */
		downloadReport: (id) => download(`/programs/${enc(id)}/report.pdf`, 'program-report.pdf'),
		/** @param {string} id */
		allowListing: (id) => get(`/programs/${enc(id)}/allow-listing`)
	},
	recipients: {
		/** @param {PortalListQuery} query */
		list: (query) => get(`/recipients?${listQuery(query)}`),
		/** @param {string} id */
		get: (id) => get(`/recipients/${enc(id)}`),
		/** @param {string} id @param {PortalListQuery} query */
		history: (id, query) => get(`/recipients/${enc(id)}/history?${listQuery(query)}`)
	},
	groups: {
		/** @param {PortalListQuery} query */
		list: (query) => get(`/groups?${listQuery(query)}`),
		/** @param {string} id */
		get: (id) => get(`/groups/${enc(id)}`),
		/** @param {string} id @param {PortalListQuery} query */
		recipients: (id, query) => get(`/groups/${enc(id)}/recipients?${listQuery(query)}`)
	}
};
