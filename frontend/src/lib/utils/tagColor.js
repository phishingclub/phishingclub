// Tag chip colors, the same palette a Bait Box uses, so a tag shows the color
// its Bait Box gave it. A named color is only ever used as a lookup key and a
// custom color only reaches a style after it matched the strict hex pattern,
// so neither a Bait Box nor a stored value can put free text into a class or a
// style. The class strings are written out in full so Tailwind generates them.

// the named colors in the order the color picker shows them, with the class
// of their swatch
export const TAG_COLORS = [
	{ key: 'slate', dot: 'bg-slate-500' },
	{ key: 'red', dot: 'bg-red-500' },
	{ key: 'orange', dot: 'bg-orange-500' },
	{ key: 'amber', dot: 'bg-amber-500' },
	{ key: 'green', dot: 'bg-green-500' },
	{ key: 'teal', dot: 'bg-teal-500' },
	{ key: 'sky', dot: 'bg-sky-500' },
	{ key: 'blue', dot: 'bg-blue-500' },
	{ key: 'violet', dot: 'bg-violet-500' },
	{ key: 'pink', dot: 'bg-pink-500' }
];
const TAG_DOT = Object.fromEntries(TAG_COLORS.map((c) => [c.key, c.dot]));
const TAG_DOT_NEUTRAL = 'bg-gray-300 dark:bg-gray-500';

const TAG_CHIP = {
	slate: 'bg-slate-100 text-slate-700 dark:bg-slate-400/15 dark:text-slate-200',
	red: 'bg-red-100 text-red-700 dark:bg-red-400/15 dark:text-red-200',
	orange: 'bg-orange-100 text-orange-700 dark:bg-orange-400/15 dark:text-orange-200',
	amber: 'bg-amber-100 text-amber-800 dark:bg-amber-400/15 dark:text-amber-200',
	green: 'bg-green-100 text-green-700 dark:bg-green-400/15 dark:text-green-200',
	teal: 'bg-teal-100 text-teal-700 dark:bg-teal-400/15 dark:text-teal-200',
	sky: 'bg-sky-100 text-sky-700 dark:bg-sky-400/15 dark:text-sky-200',
	blue: 'bg-blue-100 text-blue-700 dark:bg-blue-400/15 dark:text-blue-200',
	violet: 'bg-violet-100 text-violet-700 dark:bg-violet-400/15 dark:text-violet-200',
	pink: 'bg-pink-100 text-pink-700 dark:bg-pink-400/15 dark:text-pink-200'
};
const TAG_CHIP_NEUTRAL = 'bg-grayblue-light text-slate-700 dark:bg-gray-700 dark:text-gray-200';
// a custom color chip has no background class, its tint comes from
// tagChipStyle, and the text stays readable on any tint in both themes
const TAG_CHIP_HEX = 'text-gray-800 dark:text-gray-100';

const own = (map, key) =>
	typeof key === 'string' && Object.prototype.hasOwnProperty.call(map || {}, key);

// isHex reports whether a color is a custom one, a strict six digit lowercase
// hex like #1a2b3c
export function isHex(key) {
	return typeof key === 'string' && /^#[0-9a-f]{6}$/.test(key);
}

// tagColorOf returns the color of a tag: the one an admin picked for the tag
// name, else the one the tag came with from its Bait Box, else none. picked
// is the map of the tagColors store.
export function tagColorOf(picked, name, fallback = '') {
	if (own(picked, name) && typeof picked[name] === 'string' && picked[name]) {
		return picked[name];
	}
	return typeof fallback === 'string' ? fallback : '';
}

// the chip classes of a color, neutral gray for none or an unknown one.
// hasOwnProperty keeps a key like "constructor" from resolving a member every
// object has.
export function tagChipClass(key) {
	if (isHex(key)) return TAG_CHIP_HEX;
	return own(TAG_CHIP, key) ? TAG_CHIP[key] : TAG_CHIP_NEUTRAL;
}

// the inline style of a custom color chip, a faint tint of the color. Empty
// for a named color or none.
export function tagChipStyle(key) {
	return isHex(key) ? `background-color: ${key}2e;` : '';
}

// the class of the round swatch of a color, neutral for none or unknown
export function tagDotClass(key) {
	if (isHex(key)) return '';
	return own(TAG_DOT, key) ? TAG_DOT[key] : TAG_DOT_NEUTRAL;
}

// the inline style of the swatch of a custom color, empty otherwise
export function tagDotStyle(key) {
	return isHex(key) ? `background-color: ${key};` : '';
}
