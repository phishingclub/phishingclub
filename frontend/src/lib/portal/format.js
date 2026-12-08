// Small helpers shared by the portal pages.

/** the state of a campaign or program as StatusBadge tone and label */
export const stateBadge = (state) =>
	({
		active: { tone: 'active', label: 'Active' },
		upcoming: { tone: 'scheduled', label: 'Upcoming' },
		completed: { tone: 'neutral', label: 'Completed' }
	})[state] ?? { tone: 'neutral', label: '' };

/**
 * A share as a percent text with one decimal, as the trend chart shows it,
 * or null without a base. The text has no percent sign.
 */
export const percent = (part, base) =>
	base > 0 && part != null ? ((part / base) * 100).toFixed(1) : null;

/** a share tile line of StatTiles: the percent of part in base, named by relativeTo */
export const shareOf = (part, base, relativeTo) => ({
	value: percent(part, base) ?? '0.0',
	baseValue: part == null ? 0 : base,
	relativeTo
});

/** a date and time in the browser time zone */
export const formatDateTime = (value) => {
	if (!value) return '';
	const d = new Date(value);
	if (Number.isNaN(d.getTime())) return '';
	return d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
};

/** a short date and time in the browser time zone, for table cells */
export const formatShortDateTime = (value) => {
	if (!value) return '';
	const d = new Date(value);
	if (Number.isNaN(d.getTime())) return '';
	return d.toLocaleString(undefined, { dateStyle: 'short', timeStyle: 'short' });
};

/** a date in the browser time zone */
export const formatDate = (value) => {
	if (!value) return '';
	const d = new Date(value);
	if (Number.isNaN(d.getTime())) return '';
	return d.toLocaleDateString(undefined, { dateStyle: 'medium' });
};

/** a count with digit grouping, or empty for null */
export const formatCount = (n) => (n == null ? '' : Number(n).toLocaleString());

/** first and last name, falling back to the email */
export const fullName = (r) =>
	[r?.firstName, r?.lastName].filter(Boolean).join(' ') || r?.name || r?.email || '';

/**
 * The paging query of a table, with the sort column label mapped to the
 * server column. A label without a mapping leaves the sort to the server.
 * @param {*} params a table URL params object
 * @param {Object<string, string>} sortColumns
 */
export const pageQuery = (params, sortColumns = {}) => {
	const sortBy = sortColumns[params.sortBy] ?? sortColumns[String(params.sortBy).toLowerCase()] ?? '';
	return {
		currentPage: params.currentPage,
		perPage: params.perPage,
		sortBy,
		sortOrder: sortBy ? params.sortOrder : '',
		search: params.search
	};
};

/** true for a response that means the thing is not there for this user */
export const isNotFound = (res) => res.statusCode === 404;

/** true for a response that means the view exists but is turned off for this portal */
export const isTurnedOff = (res) => res.statusCode === 403;

/** the plain note shown in place of a view the portal policy turned off */
export const TURNED_OFF_TEXT = 'Turned off';

// the Button background for the one primary action of a page, in the accent
export const ACCENT_BUTTON = 'bg-[var(--portal-accent)] !text-[color:var(--portal-on-accent)]';
