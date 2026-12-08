// Contrast helpers for the portal accent colour: the login colour on the sign
// in page, the portal colour after sign in. The operator picks any
// colour, so text and focus colours are worked out here to stay readable.

export const DEFAULT_ACCENT = '#445ecc';
const LIGHT_BG = '#ffffff';
const DARK_BG = '#111827';
const DARK_TEXT = '#111827';
const LIGHT_TEXT = '#ffffff';

/** @param {string} value */
export const isHexColor = (value) => typeof value === 'string' && /^#[0-9a-fA-F]{6}$/.test(value);

/** @param {string} hex */
const toRGB = (hex) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16));

/** @param {number[]} rgb */
const toHex = (rgb) =>
	'#' + rgb.map((c) => Math.round(Math.min(255, Math.max(0, c))).toString(16).padStart(2, '0')).join('');

/** relative luminance as defined by WCAG @param {string} hex */
export const luminance = (hex) => {
	const [r, g, b] = toRGB(hex).map((c) => {
		const s = c / 255;
		return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
	});
	return 0.2126 * r + 0.7152 * g + 0.0722 * b;
};

/** @param {string} a @param {string} b */
export const contrast = (a, b) => {
	const la = luminance(a);
	const lb = luminance(b);
	return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
};

/** the text colour with the most contrast on the accent @param {string} accent */
export const textOn = (accent) =>
	contrast(accent, LIGHT_TEXT) >= contrast(accent, DARK_TEXT) ? LIGHT_TEXT : DARK_TEXT;

/**
 * Moves the colour toward black or white in small steps until it reaches the
 * wanted contrast on the background.
 * @param {string} hex
 * @param {string} bg
 * @param {number} wanted
 */
const readableOn = (hex, bg, wanted) => {
	const toward = luminance(bg) > 0.5 ? [0, 0, 0] : [255, 255, 255];
	const start = toRGB(hex);
	for (let step = 0; step <= 20; step++) {
		const t = step / 20;
		const mixed = toHex(start.map((c, i) => c + (toward[i] - c) * t));
		if (contrast(mixed, bg) >= wanted) return mixed;
	}
	return toHex(toward);
};

/**
 * The CSS variables of an accent colour. Links and focus rings get a version of
 * the accent that reads on the light and on the dark page background.
 * @param {string|null} accent
 */
export const accentVariables = (accent) => {
	const base = isHexColor(accent) ? accent : DEFAULT_ACCENT;
	const onAccent = textOn(base);
	return {
		'--portal-accent': base,
		'--portal-on-accent': onAccent,
		// the white sort arrow images turn dark on a light accent
		'--portal-on-accent-icon': onAccent === LIGHT_TEXT ? 'none' : 'brightness(0)',
		'--portal-link-light': readableOn(base, LIGHT_BG, 4.5),
		'--portal-link-dark': readableOn(base, DARK_BG, 4.5)
	};
};

/** sets the accent variables on the document root @param {string|null} accent */
export const applyAccent = (accent) => {
	const vars = accentVariables(accent);
	for (const [key, value] of Object.entries(vars)) {
		document.documentElement.style.setProperty(key, value);
	}
};
