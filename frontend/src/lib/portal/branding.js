// Branding of the company portal, loaded from the public branding route. The
// image style helpers match the admin branding so a slot looks the same in the
// admin preview and in the portal.
import { writable } from 'svelte/store';
import { portalApi, isPortalUnavailable, brandingImageURL } from '$lib/api/portalApi.js';

export const PORTAL_SLOT = {
	headerLogo: 'header-logo',
	loginLogo: 'login-logo',
	loginSideImage: 'login-side-image'
};

export const DEFAULT_TITLE = 'Phishing and awareness portal';

const defaultDisplay = (slot) => ({
	fit: slot === PORTAL_SLOT.loginSideImage ? 'cover' : 'contain',
	scale: 100,
	background: 'none',
	positionX: slot === PORTAL_SLOT.loginLogo ? 'left' : 'center',
	positionY: slot === PORTAL_SLOT.loginLogo ? 'top' : 'center'
});

const initial = () => ({
	// loading, ready or unavailable
	status: 'loading',
	title: DEFAULT_TITLE,
	// the login color, used on the sign in page
	accentColor: null,
	// the color after sign in, the server gives the login color when none is set
	portalColor: null,
	headerLogo: 'default',
	loginLogo: 'default',
	loginSideImage: 'default',
	loginSideImageHidden: true,
	display: {},
	version: '',
	sso: { enabled: false, label: 'Sign in with SSO', ssoOnly: false, discover: false },
	// the shared login host serves the global branding until sign in
	sharedHost: false
});

export const portalBranding = writable(initial());

let inFlight = null;
let latest = 0;

/**
 * Loads the branding; calls while one runs share it. reload starts a new one
 * whose answer wins over any older one still running, for after sign in and
 * sign out on the shared login host. before runs ahead of the request and
 * calls made meanwhile share the load. A failure keeps the built in look.
 * @param {{ reload?: boolean, before?: () => Promise<unknown> }} [options]
 */
export const loadPortalBranding = async ({ reload = false, before = null } = {}) => {
	if (inFlight && !reload) return inFlight;
	const id = ++latest;
	const run = (async () => {
		let next;
		try {
			if (before) await before();
			const res = await portalApi.branding.get();
			if (isPortalUnavailable(res)) {
				next = { ...initial(), status: 'unavailable' };
			} else {
				const d = res.success && res.data ? res.data : {};
				const title = typeof d.title === 'string' && d.title.trim() ? d.title : DEFAULT_TITLE;
				const accent = d.accentColor ?? null;
				next = {
					...initial(),
					status: 'ready',
					title,
					accentColor: accent,
					portalColor: d.portalColor ?? accent,
					headerLogo: d.headerLogo === 'custom' ? 'custom' : 'default',
					loginLogo: d.loginLogo === 'custom' ? 'custom' : 'default',
					loginSideImage: d.loginSideImage === 'custom' ? 'custom' : 'default',
					loginSideImageHidden: d.loginSideImageHidden !== false,
					display: d.display || {},
					version: d.version ?? '',
					sso: {
						enabled: !!d.sso?.enabled,
						label: d.sso?.label || 'Sign in with SSO',
						ssoOnly: !!d.sso?.enabled && !!d.sso?.ssoOnly && !d.sso?.discover,
						discover: !!d.sso?.discover
					},
					sharedHost: d.sharedHost === true
				};
			}
		} catch (e) {
			console.error('failed to load branding', e);
			next = { ...initial(), status: 'ready' };
		}
		// an older answer must not replace a newer one
		if (id !== latest) return;
		portalBranding.set(next);
	})();
	inFlight = run;
	try {
		await run;
	} finally {
		if (inFlight === run) inFlight = null;
	}
};

/**
 * the image URL of a custom slot, or empty for the built in look
 * @param {ReturnType<typeof initial>} state
 * @param {string} slot
 */
export const slotImage = (state, slot) => {
	const key = {
		[PORTAL_SLOT.headerLogo]: 'headerLogo',
		[PORTAL_SLOT.loginLogo]: 'loginLogo',
		[PORTAL_SLOT.loginSideImage]: 'loginSideImage'
	}[slot];
	return state[key] === 'custom' ? brandingImageURL(slot, state.version) : '';
};

/** @param {ReturnType<typeof initial>} state @param {string} slot */
export const slotDisplay = (state, slot) => ({ ...defaultDisplay(slot), ...(state.display?.[slot] || {}) });

const BACKGROUNDS = { none: 'transparent', light: '#ffffff', dark: '#111827' };
const FITS = ['contain', 'cover', 'fill', 'none', 'scale-down'];
const POSITIONS_X = ['left', 'center', 'right'];
const POSITIONS_Y = ['top', 'center', 'bottom'];

// only known values reach the style attribute
export const imageStyle = (display) => {
	const d = display || {};
	const fit = FITS.includes(d.fit) ? d.fit : 'contain';
	const scaleNumber = Number(d.scale);
	const scale = (Number.isFinite(scaleNumber) ? Math.min(400, Math.max(10, scaleNumber)) : 100) / 100;
	const x = POSITIONS_X.includes(d.positionX) ? d.positionX : 'center';
	const y = POSITIONS_Y.includes(d.positionY) ? d.positionY : 'center';
	return (
		`width:100%;height:100%;object-fit:${fit};object-position:${x} ${y};` +
		`transform:scale(${scale});transform-origin:${x} ${y};`
	);
};

export const boxStyle = (display) =>
	`background:${BACKGROUNDS[display?.background] || 'transparent'};overflow:hidden;`;
